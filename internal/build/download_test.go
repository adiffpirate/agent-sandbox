package build

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDownloadBaseBadMagic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "not-qcow2")
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "vm-base-image.qcow2")
	if err := DownloadBase(context.Background(), dest, srv.URL, nil); !errors.Is(err, ErrBadQcow2) {
		t.Fatalf("DownloadBase error = %v, want ErrBadQcow2", err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Errorf("bad image still exists after download: %v", err)
	}
}

func TestDownloadBaseMagicOk(t *testing.T) {
	body := append([]byte("QFI\xfb"), make([]byte, 64)...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(body)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "vm-base-image.qcow2")
	if err := DownloadBase(context.Background(), dest, srv.URL, nil); err != nil {
		t.Fatalf("DownloadBase: %v", err)
	}
	data, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read downloaded image: %v", err)
	}
	if string(data) != string(body) {
		t.Errorf("downloaded bytes = %q, want %q", data, body)
	}
	info, err := os.Stat(dest)
	if err != nil {
		t.Fatalf("stat downloaded image: %v", err)
	}
	if got := info.Mode().Perm(); got != 0444 {
		t.Errorf("downloaded image mode = %04o, want 0444", got)
	}
}

func TestDownloadBaseSkipsExisting(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "vm-base-image.qcow2")
	if err := os.WriteFile(dest, []byte("existing"), 0444); err != nil {
		t.Fatal(err)
	}
	if err := DownloadBase(context.Background(), dest, srv.URL, nil); err != nil {
		t.Fatalf("DownloadBase with existing file: %v", err)
	}
	if hits.Load() != 0 {
		t.Errorf("server hit %d times for an existing image", hits.Load())
	}
	data, err := os.ReadFile(dest)
	if err != nil || string(data) != "existing" {
		t.Errorf("existing image changed: data=%q err=%v", data, err)
	}
}

func TestResolvePinsWin(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `{"version":"9.9.9"}`)
	}))
	defer srv.Close()
	setPinURLs(t, srv.URL, srv.URL)

	got, err := ResolveOpenCodeVersion(context.Background(), "2.2.7", "cli-linux-x64")
	if err != nil || got != "2.2.7" {
		t.Fatalf("ResolveOpenCodeVersion with pin = (%q, %v), want (2.2.7, nil)", got, err)
	}
	webui, err := ResolveHermesWebuiVersion(context.Background(), "v0.52.735")
	if err != nil || webui != "v0.52.735" {
		t.Fatalf("ResolveHermesWebuiVersion with pin = (%q, %v), want (v0.52.735, nil)", webui, err)
	}
	if hits.Load() != 0 {
		t.Errorf("network was contacted %d times despite pins", hits.Load())
	}
}

// TestResolveWebuiRejectsBogusPin: an unresolvable Hermes tag must fail on the
// host with an error that names Hermes resolution, before a guest is booted.
func TestResolveWebuiRejectsBogusPin(t *testing.T) {
	got, err := ResolveHermesWebuiVersion(context.Background(), "definitely-not-a-tag")
	if err == nil || got != "" {
		t.Fatalf("ResolveHermesWebuiVersion with bogus pin = (%q, %v), want an error", got, err)
	}
	if !strings.Contains(err.Error(), "hermes-webui") || !strings.Contains(err.Error(), "pin") {
		t.Errorf("error = %q, want it to name the Hermes pin", err)
	}
}

func TestResolveOpenCodeFromMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"name":"@opencode/cli-linux-x64","version":"2.2.9"}`)
	}))
	defer srv.Close()
	setPinURLs(t, srv.URL, srv.URL)

	got, err := ResolveOpenCodeVersion(context.Background(), "", "cli-linux-x64")
	if err != nil || got != "2.2.9" {
		t.Fatalf("ResolveOpenCodeVersion = (%q, %v), want (2.2.9, nil)", got, err)
	}
}

func TestResolveWebuiSkipsExpTags(t *testing.T) {
	if want := "https://api.github.com/repos/nesquena/hermes-webui/tags?per_page=30"; hermesWebuiTagsURLDefault != want {
		t.Errorf("default tags URL = %q, want %q", hermesWebuiTagsURLDefault, want)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/nesquena/hermes-webui/tags" || r.URL.Query().Get("per_page") != "30" {
			t.Errorf("tags request = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		fmt.Fprint(w, `[{"name":"exp-123"},{"name":"v0.52.735"},{"name":"v0.53.0"}]`)
	}))
	defer srv.Close()
	setPinURLs(t, srv.URL, srv.URL+"/repos/nesquena/hermes-webui/tags?per_page=30")

	got, err := ResolveHermesWebuiVersion(context.Background(), "")
	if err != nil || got != "v0.52.735" {
		t.Fatalf("ResolveHermesWebuiVersion = (%q, %v), want (v0.52.735, nil)", got, err)
	}
}

func setPinURLs(t *testing.T, opencode, webui string) {
	t.Helper()
	oldCode, oldWebui := opencodeMetadataURL, hermesWebuiTagsURL
	opencodeMetadataURL, hermesWebuiTagsURL = opencode, webui
	t.Cleanup(func() {
		opencodeMetadataURL, hermesWebuiTagsURL = oldCode, oldWebui
	})
}
