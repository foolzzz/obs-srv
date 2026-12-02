package admin

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/foolzzz/obs-srv/internal/config"
	"github.com/foolzzz/obs-srv/pkg/api"
)

// limitHandler is an admin handler with one account "admin" whose password
// is pw, hashed at cost.
func limitHandler(t *testing.T, pw string, cost int) http.Handler {
	t.Helper()
	old := config.AdminBcryptCost
	config.AdminBcryptCost = cost
	t.Cleanup(func() { config.AdminBcryptCost = old })
	hash, err := config.HashAdminPassword(pw)
	if err != nil {
		t.Fatal(err)
	}
	accts := []config.AdminAccount{{Name: "admin", PasswordBcrypt: hash}}
	return New(Deps{
		Config:   &config.Config{ConfigFile: filepath.Join(t.TempDir(), "config.yaml")},
		Accounts: func() []config.AdminAccount { return accts },
	})
}

func limitLogin(h http.Handler, remote, pw string) int {
	req := httptest.NewRequest("POST", "http://127.0.0.1:6066"+api.PathAdminLogin, strings.NewReader(`{"name":"admin","password":"`+pw+`"}`))
	req.RemoteAddr = remote
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

// The limit is "3 failures in a minute block the address", which is meant to
// bound password guesses. Concurrent logins all pass the blocked() check before
// any of them records its failure, so a burst from one address gets as many
// bcrypt checks (guesses, and ~250 ms of CPU each at cost 12) as it sends.
func TestConcurrentLoginsAreBoundedByTheLimit(t *testing.T) {
	const pw = "the right password"
	h := limitHandler(t, pw, 10) // slow enough that the burst overlaps
	const n = 24
	codes := make([]int, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			guess := fmt.Sprintf("wrong guess %02d", i)
			if i == n-1 {
				guess = pw
			}
			codes[i] = limitLogin(h, "127.0.0.1:40000", guess)
		}(i)
	}
	close(start)
	wg.Wait()
	checked := 0 // answers that needed a bcrypt check: 401 (wrong) or 200 (right)
	for _, c := range codes {
		if c == http.StatusUnauthorized || c == http.StatusOK {
			checked++
		}
	}
	if checked > failMax {
		t.Errorf("one address got %d password checks in one burst (limit %d); the right guess answered %d; codes %v",
			checked, failMax, codes[n-1], codes)
	}
}

// When the limiter tracks maxTracked addresses, fail() stops recording new
// ones: from then on a new address is never blocked.
func TestLimiterDoesNotFailOpenWhenFull(t *testing.T) {
	h := limitHandler(t, "the right password", 4)
	for i := 0; i < maxTracked; i++ {
		limitLogin(h, fmt.Sprintf("10.%d.%d.1:1", i/250, i%250), "wrong guess")
	}
	var got []int
	for i := 0; i < 6; i++ {
		got = append(got, limitLogin(h, "192.0.2.7:1", "wrong guess"))
	}
	if got[len(got)-1] != http.StatusTooManyRequests {
		t.Errorf("an address beyond the tracked %d is never blocked: %v", maxTracked, got)
	}
}

// On Linux every 127.0.0.0/8 address is local and any user can bind it as the
// source address, so a per-address limit on a loopback listener gives a local
// guesser a fresh budget per address.
func TestLoopbackAddressesShareOneBucket(t *testing.T) {
	h := limitHandler(t, "the right password", 4)
	for i := 0; i < failMax; i++ {
		limitLogin(h, "127.0.0.1:1", "wrong guess")
	}
	if c := limitLogin(h, "127.0.0.1:1", "wrong guess"); c != http.StatusTooManyRequests {
		t.Fatalf("127.0.0.1 not blocked: %d", c)
	}
	if c := limitLogin(h, "127.0.0.2:1", "wrong guess"); c != http.StatusTooManyRequests {
		t.Errorf("127.0.0.2 gets a fresh budget while 127.0.0.1 is blocked: %d", c)
	}
}

// bcrypt only reads 72 bytes, and CompareHashAndPassword (x/crypto v0.31.0)
// does not reject longer input: a 72-byte password followed by anything logs in.
func TestLoginIgnoresBytesPast72(t *testing.T) {
	pw := strings.Repeat("p", 72)
	h := limitHandler(t, pw, 4)
	if c := limitLogin(h, "10.0.0.1:1", pw); c != http.StatusOK {
		t.Fatalf("the real password: %d", c)
	}
	if c := limitLogin(h, "10.0.0.2:1", pw+"-and-more"); c != http.StatusUnauthorized {
		t.Errorf("a password longer than 72 bytes with the right prefix: %d, want 401", c)
	}
}
