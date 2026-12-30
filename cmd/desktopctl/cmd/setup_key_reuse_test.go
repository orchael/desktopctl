package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEnsureGitHubSSHKeyRegistered_ReusesRegisteredKey(t *testing.T) {
	pub, priv, err := generateSSHKeyPair("owner")
	if err != nil {
		t.Fatal(err)
	}
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
			w.WriteHeader(http.StatusCreated)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]string{{"key": strings.Join(strings.Fields(pub)[:2], " ")}})
	}))
	defer srv.Close()
	origURL := githubAPIBase
	githubAPIBase = srv.URL
	defer func() { githubAPIBase = origURL }()
	if err := ensureGitHubSSHKeyRegistered(context.Background(), "token", "owner", priv, pub); err != nil {
		t.Fatal(err)
	}
	if posts != 0 {
		t.Fatalf("registered an existing key %d times", posts)
	}
}

func TestEnsureGitHubSSHKeyRegistered_RepairsMissingKey(t *testing.T) {
	pub, priv, err := generateSSHKeyPair("owner")
	if err != nil {
		t.Fatal(err)
	}
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["key"] != strings.TrimSpace(pub) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]string{})
	}))
	defer srv.Close()
	origURL := githubAPIBase
	githubAPIBase = srv.URL
	defer func() { githubAPIBase = origURL }()
	if err := ensureGitHubSSHKeyRegistered(context.Background(), "token", "owner", priv, pub); err != nil {
		t.Fatal(err)
	}
	if posts != 1 {
		t.Fatalf("registered missing key %d times, want once", posts)
	}
}

func TestEnsureGitHubSSHKeyRegistered_RejectsUnverifiableOrMismatchedKey(t *testing.T) {
	pub, priv, err := generateSSHKeyPair("owner")
	if err != nil {
		t.Fatal(err)
	}
	otherPub, _, err := generateSSHKeyPair("owner")
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	origURL := githubAPIBase
	githubAPIBase = srv.URL
	defer func() { githubAPIBase = origURL }()
	if err := ensureGitHubSSHKeyRegistered(context.Background(), "token", "owner", priv, pub); err == nil || !strings.Contains(err.Error(), "cannot list GitHub SSH keys") {
		t.Fatalf("expected scoped permission error, got %v", err)
	}
	if err := ensureGitHubSSHKeyRegistered(context.Background(), "token", "owner", priv, otherPub); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected mismatched key error, got %v", err)
	}
	if requests != 1 {
		t.Fatalf("mismatched key contacted GitHub: %d requests", requests)
	}
}
