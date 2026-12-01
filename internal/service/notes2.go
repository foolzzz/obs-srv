package service

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/foolzzz/obs-srv/internal/datefmt"
	"github.com/foolzzz/obs-srv/internal/ofm"
	"github.com/foolzzz/obs-srv/internal/vault"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// Word counts, templates and daily notes. Templates and daily notes follow the
// vault's Obsidian settings (.obsidian/templates.json, .obsidian/daily-notes.json).

const (
	defaultDateFormat = "YYYY-MM-DD"
	defaultTimeFormat = "HH:mm"
	isoDay            = "2006-01-02"
)

type templatesSettings struct {
	Folder     string `json:"folder"`
	DateFormat string `json:"dateFormat"`
	TimeFormat string `json:"timeFormat"`
}

type dailySettings struct {
	Folder   string `json:"folder"`
	Format   string `json:"format"`
	Template string `json:"template"`
}

// loadSettings reads a JSON settings file under .obsidian into v. A missing or
// unreadable file leaves v untouched (defaults apply); the file is read
// straight from disk because the index hides dot-folders.
func (s *Service) loadSettings(name string, v any) {
	if s.Root == "" {
		return
	}
	data, err := os.ReadFile(filepath.Join(s.Root, ".obsidian", name))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.log.Warn("cannot read obsidian settings", "file", name, "err", err.Error())
		}
		return
	}
	if err := json.Unmarshal(data, v); err != nil {
		s.log.Warn("invalid obsidian settings, using defaults", "file", name, "err", err.Error())
	}
}

func (s *Service) templatesSettings() templatesSettings {
	var cfg templatesSettings
	s.loadSettings("templates.json", &cfg)
	cfg.Folder = cleanFolder(cfg.Folder)
	if cfg.DateFormat == "" {
		cfg.DateFormat = defaultDateFormat
	}
	if cfg.TimeFormat == "" {
		cfg.TimeFormat = defaultTimeFormat
	}
	return cfg
}

func (s *Service) dailySettings() dailySettings {
	var cfg dailySettings
	s.loadSettings("daily-notes.json", &cfg)
	cfg.Folder = cleanFolder(cfg.Folder)
	if strings.TrimSpace(cfg.Format) == "" {
		cfg.Format = defaultDateFormat
	}
	cfg.Template = strings.TrimSpace(cfg.Template)
	return cfg
}

// cleanFolder normalises a configured folder to a slash-separated path
// without leading or trailing slashes; "" and "/" mean the vault root.
func cleanFolder(f string) string {
	f = strings.TrimSpace(strings.ReplaceAll(f, "\\", "/"))
	f = strings.Trim(f, "/")
	if f == "" || f == "." {
		return ""
	}
	return path.Clean(f)
}

// WordCount counts words and characters of one note, excluding frontmatter.
func (s *Service) WordCount(ctx context.Context, req api.WordCountRequest) (api.WordCountResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.WordCountResponse{}, err
	}
	if strings.TrimSpace(req.Path) == "" {
		return api.WordCountResponse{}, api.Errorf(api.CodeBadRequest, "path must not be empty")
	}
	p, err := resolveRef(snap, req.Path, req.From)
	if err != nil {
		return api.WordCountResponse{}, err
	}
	if snap.Notes[p] == nil {
		return api.WordCountResponse{}, api.Errorf(api.CodeBadRequest, "%q is not a markdown note", p)
	}
	text, err := s.readTextFile(p)
	if err != nil {
		return api.WordCountResponse{}, s.fail("wordcount", err)
	}
	w, c := ofm.WordCount([]byte(text))
	return api.WordCountResponse{Path: p, Words: w, Characters: c}, nil
}

// templateNames lists templates under folder as (name, vault path) pairs
// sorted by name.
func templateNames(paths []string, folder string) (names, files []string) {
	prefix := strings.ToLower(folder) + "/"
	type pair struct{ name, path string }
	var ps []pair
	for _, p := range paths {
		if len(p) <= len(prefix) || !strings.EqualFold(p[:len(prefix)], prefix) {
			continue
		}
		if !strings.EqualFold(path.Ext(p), ".md") {
			continue
		}
		rel := p[len(prefix):]
		ps = append(ps, pair{rel[:len(rel)-3], p})
	}
	sort.Slice(ps, func(i, j int) bool { return ps[i].name < ps[j].name })
	for _, p := range ps {
		names = append(names, p.name)
		files = append(files, p.path)
	}
	return names, files
}

func (s *Service) Templates(ctx context.Context, req api.TemplatesRequest) (api.TemplatesResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.TemplatesResponse{}, err
	}
	cfg := s.templatesSettings()
	resp := api.TemplatesResponse{Folder: cfg.Folder, Templates: []string{}}
	if cfg.Folder == "" {
		return resp, nil
	}
	paths := make([]string, 0, len(snap.Notes))
	for p := range snap.Notes {
		paths = append(paths, p)
	}
	if names, _ := templateNames(paths, cfg.Folder); names != nil {
		resp.Templates = names
	}
	return resp, nil
}

func (s *Service) TemplateRead(ctx context.Context, req api.TemplateReadRequest) (api.TemplateReadResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.TemplateReadResponse{}, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return api.TemplateReadResponse{}, api.Errorf(api.CodeBadRequest, "name must not be empty")
	}
	cfg := s.templatesSettings()
	if cfg.Folder == "" {
		return api.TemplateReadResponse{}, api.Errorf(api.CodeNotFound, "no templates folder is configured")
	}
	name = strings.TrimSuffix(name, ".md")
	p, err := vault.CleanPath(cfg.Folder + "/" + name + ".md")
	if err != nil {
		return api.TemplateReadResponse{}, api.Errorf(api.CodeBadRequest, "invalid template name %q", req.Name)
	}
	exact, ok := snap.Lookup(p)
	if !ok || snap.Notes[exact] == nil {
		return api.TemplateReadResponse{}, api.Errorf(api.CodeNotFound, "template %q not found", name)
	}
	content, err := s.readTextFile(exact)
	if err != nil {
		return api.TemplateReadResponse{}, s.fail("template_read", err)
	}
	if req.Resolve {
		at, err := s.parseWhen(req.Date)
		if err != nil {
			return api.TemplateReadResponse{}, err
		}
		content = resolveTemplate(content, req.Title, at, cfg)
	}
	return api.TemplateReadResponse{Name: name, Path: exact, Content: content}, nil
}

// parseWhen turns a request date into the instant used for {{date}} and
// {{time}}. An RFC 3339 value is used as is. A bare YYYY-MM-DD keeps the
// current time of day in the configured zone. Empty means now.
func (s *Service) parseWhen(date string) (time.Time, error) {
	now := s.Now().In(s.Location)
	date = strings.TrimSpace(date)
	if date == "" {
		return now, nil
	}
	if t, err := time.Parse(time.RFC3339, date); err == nil {
		return t, nil
	}
	if d, err := time.ParseInLocation(isoDay, date, s.Location); err == nil {
		return time.Date(d.Year(), d.Month(), d.Day(), now.Hour(), now.Minute(), now.Second(), now.Nanosecond(), s.Location), nil
	}
	return time.Time{}, api.Errorf(api.CodeBadRequest, "date %q is neither RFC 3339 nor YYYY-MM-DD", date)
}

var templateVar = regexp.MustCompile(`\{\{(title|date|time)(?::([^{}]*))?\}\}`)

// resolveTemplate replaces {{title}}, {{date}}, {{time}} and the
// {{date:FORMAT}} / {{time:FORMAT}} forms. Unknown variables are left alone.
func resolveTemplate(content, title string, at time.Time, cfg templatesSettings) string {
	return templateVar.ReplaceAllStringFunc(content, func(m string) string {
		sub := templateVar.FindStringSubmatch(m)
		format := sub[2]
		switch sub[1] {
		case "title":
			if m != "{{title}}" {
				return m
			}
			return title
		case "date":
			if format == "" {
				format = cfg.DateFormat
			}
		case "time":
			if format == "" {
				format = cfg.TimeFormat
			}
		}
		return datefmt.Format(at, format)
	})
}

// Daily reports the daily note for a date: its path, whether it exists, and
// the resolved template content to create it from.
func (s *Service) Daily(ctx context.Context, req api.DailyRequest) (api.DailyResponse, error) {
	_, snap, err := s.begin(ctx)
	if err != nil {
		return api.DailyResponse{}, err
	}
	now := s.Now().In(s.Location)
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.Location)
	if d := strings.TrimSpace(req.Date); d != "" {
		parsed, err := time.ParseInLocation(isoDay, d, s.Location)
		if err != nil {
			return api.DailyResponse{}, api.Errorf(api.CodeBadRequest, "date %q is not YYYY-MM-DD", req.Date)
		}
		day = parsed
	}
	cfg := s.dailySettings()
	rel := datefmt.Format(day, cfg.Format) + ".md"
	if cfg.Folder != "" {
		rel = cfg.Folder + "/" + rel
	}
	p, err := vault.CleanPath(rel)
	if err != nil {
		return api.DailyResponse{}, api.Errorf(api.CodeBadRequest, "daily note path %q is invalid: %s", rel, api.AsError(err).Message)
	}
	resp := api.DailyResponse{Date: day.Format(isoDay), Path: p}
	if exact, ok := snap.Lookup(p); ok {
		resp.Path, resp.Exists = exact, true
	}
	if cfg.Template == "" {
		return resp, nil
	}
	tp, err := vault.CleanPath(strings.TrimSuffix(cfg.Template, ".md") + ".md")
	if err != nil {
		s.log.Warn("daily note template path is invalid", "err", err.Error())
		return resp, nil
	}
	if exact, ok := snap.Lookup(tp); ok {
		tp = exact
	}
	content, err := s.readTextFile(tp)
	if err != nil {
		if api.AsError(err).Code != api.CodeNotFound {
			return api.DailyResponse{}, s.fail("daily", err)
		}
		s.log.Warn("daily note template not found", "template", tp)
		return resp, nil
	}
	at := time.Date(day.Year(), day.Month(), day.Day(), now.Hour(), now.Minute(), now.Second(), now.Nanosecond(), s.Location)
	title := strings.TrimSuffix(path.Base(resp.Path), ".md")
	resp.Template = resolveTemplate(content, title, at, s.templatesSettings())
	return resp, nil
}
