package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"unicode/utf8"

	"github.com/foolzzz/obs-srv/internal/gitx"
	"github.com/foolzzz/obs-srv/internal/vault"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// Git-backed history of a file: its commits, the content at a commit, and a
// diff between commits (or a commit and the current content).

const (
	defaultHistoryLimit = 20
	maxHistoryLimit     = 200
)

// historyGit is the subset of *gitx.Git used by the history endpoints.
// Asserting it on s.Git keeps the exported service.Git interface unchanged.
type historyGit interface {
	ResolveCommit(ctx context.Context, commit string) (string, error)
	FileLog(ctx context.Context, path string, limit int) ([]gitx.FileLogEntry, error)
	ShowAt(ctx context.Context, commit, path string) ([]byte, bool, error)
	DiffFile(ctx context.Context, from, to, path string) (string, error)
}

// historyCleanPath validates caller, readiness and path, resolving exact case
// when the file currently exists in the index snapshot.
func (s *Service) historyCleanPath(ctx context.Context, rawPath string) (string, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return "", err
	}
	p, err := vault.CleanPath(rawPath)
	if err != nil {
		return "", err
	}
	if exact, ok := snap.Lookup(p); ok {
		p = exact
	}
	return p, nil
}

// historyRepo verifies that p belongs to a git-tracked space and that the
// service has a git backend capable of history queries.
func (s *Service) historyRepo(p string) (historyGit, error) {
	z := s.Spaces.Of(p)
	if !z.Git {
		return nil, api.Errorf(api.CodeNotFound, "space %q is not tracked by git; no history is available", z.Name)
	}
	hg, ok := s.Git.(historyGit)
	if !ok || s.Git == nil {
		return nil, api.Errorf(api.CodeNotFound, "git history is not available for this vault")
	}
	return hg, nil
}

func (s *Service) gitFail(op string, err error) error {
	if errors.Is(err, gitx.ErrInvalidCommit) {
		return api.Errorf(api.CodeBadRequest, "invalid commit hash")
	}
	if errors.Is(err, gitx.ErrUnknownCommit) {
		return api.Errorf(api.CodeNotFound, "commit not found")
	}
	s.Metrics.GitError(op)
	return s.fail(op, err)
}

// keyOf is the key name recorded in a commit's author email. Commits of
// out-of-band edits carry no key.
func (s *Service) keyOf(author, email string) string {
	if author == s.ExternalAuthor {
		return ""
	}
	return gitx.KeyOf(email)
}

func (s *Service) History(ctx context.Context, req api.HistoryRequest) (api.HistoryResponse, error) {
	p, err := s.historyCleanPath(ctx, req.Path)
	if err != nil {
		return api.HistoryResponse{}, err
	}
	hg, err := s.historyRepo(p)
	if err != nil {
		return api.HistoryResponse{}, err
	}
	limit := clamp(req.Limit, defaultHistoryLimit, 1, maxHistoryLimit)
	entries, err := hg.FileLog(ctx, p, limit)
	if err != nil {
		return api.HistoryResponse{}, s.gitFail("history", err)
	}
	if len(entries) == 0 {
		return api.HistoryResponse{}, api.Errorf(api.CodeNotFound, "no history found for %q", p)
	}
	out := make([]api.HistoryEntry, len(entries))
	for i, e := range entries {
		out[i] = api.HistoryEntry{
			CommitInfo: api.CommitInfo{
				Hash:    e.Hash,
				Author:  e.Author,
				Key:     s.keyOf(e.Author, e.Email),
				Time:    e.Time,
				Subject: e.Subject,
			},
			Change:  e.Change,
			OldPath: e.OldPath,
		}
	}
	return api.HistoryResponse{Path: p, Entries: out}, nil
}

func (s *Service) HistoryRead(ctx context.Context, req api.HistoryReadRequest) (api.HistoryReadResponse, error) {
	p, err := s.historyCleanPath(ctx, req.Path)
	if err != nil {
		return api.HistoryReadResponse{}, err
	}
	if !gitx.ValidCommit(req.Commit) {
		return api.HistoryReadResponse{}, api.Errorf(api.CodeBadRequest, "invalid commit %q: want 4 to 40 hex characters", req.Commit)
	}
	hg, err := s.historyRepo(p)
	if err != nil {
		return api.HistoryReadResponse{}, err
	}
	fullHash, err := hg.ResolveCommit(ctx, req.Commit)
	if err != nil {
		return api.HistoryReadResponse{}, s.gitFail("history_read", err)
	}
	entries, err := hg.FileLog(ctx, p, 0)
	if err != nil {
		return api.HistoryReadResponse{}, s.gitFail("history_read", err)
	}
	targetPath := p
	for _, e := range entries {
		if e.Hash == fullHash {
			if e.Path != "" {
				targetPath = e.Path
			}
			break
		}
	}
	if vault.IsHidden(targetPath) {
		return api.HistoryReadResponse{}, api.Errorf(api.CodeForbidden, "hidden path not allowed: %q", targetPath)
	}
	data, ok, err := hg.ShowAt(ctx, fullHash, targetPath)
	if err != nil {
		return api.HistoryReadResponse{}, s.gitFail("history_read", err)
	}
	if !ok {
		return api.HistoryReadResponse{}, api.Errorf(api.CodeNotFound, "file %q not found at commit %s", p, fullHash)
	}
	if !utf8.Valid(data) {
		return api.HistoryReadResponse{}, api.Errorf(api.CodeBadRequest, "file %q at commit %s is not valid UTF-8", p, fullHash)
	}
	sum := sha256.Sum256(data)
	return api.HistoryReadResponse{
		Path:    p,
		Commit:  fullHash,
		Content: string(data),
		SHA256:  hex.EncodeToString(sum[:]),
	}, nil
}

func (s *Service) HistoryDiff(ctx context.Context, req api.HistoryDiffRequest) (api.HistoryDiffResponse, error) {
	p, err := s.historyCleanPath(ctx, req.Path)
	if err != nil {
		return api.HistoryDiffResponse{}, err
	}
	if req.From == "" {
		return api.HistoryDiffResponse{}, api.Errorf(api.CodeBadRequest, "from commit is required")
	}
	if !gitx.ValidCommit(req.From) {
		return api.HistoryDiffResponse{}, api.Errorf(api.CodeBadRequest, "invalid from commit %q: want 4 to 40 hex characters", req.From)
	}
	if req.To != "" && !gitx.ValidCommit(req.To) {
		return api.HistoryDiffResponse{}, api.Errorf(api.CodeBadRequest, "invalid to commit %q: want 4 to 40 hex characters", req.To)
	}
	hg, err := s.historyRepo(p)
	if err != nil {
		return api.HistoryDiffResponse{}, err
	}
	fromFull, err := hg.ResolveCommit(ctx, req.From)
	if err != nil {
		return api.HistoryDiffResponse{}, s.gitFail("history_diff", err)
	}
	var toFull string
	if req.To != "" {
		toFull, err = hg.ResolveCommit(ctx, req.To)
		if err != nil {
			return api.HistoryDiffResponse{}, s.gitFail("history_diff", err)
		}
	}
	diff, err := hg.DiffFile(ctx, fromFull, toFull, p)
	if err != nil {
		return api.HistoryDiffResponse{}, s.gitFail("history_diff", err)
	}
	return api.HistoryDiffResponse{
		Path: p,
		From: fromFull,
		To:   toFull,
		Diff: diff,
	}, nil
}
