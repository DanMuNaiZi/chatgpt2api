package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
)

func TestLocalImagesExcludesThumbnails(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "2026", "08", "10")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"manual.webp", "manual_thumbnail.png", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	service := &ImageService{root: root}
	items, err := service.localImages()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].rel != "2026/08/10/manual.webp" {
		t.Fatalf("unexpected local images: %#v", items)
	}
}

func TestProtectedImagePathsAcceptRelativeAndPublicURLs(t *testing.T) {
	body := []byte(`{"paths":["2026/08/10/a.png"],"references":[{"url":"http://127.0.0.1:3005/images/2026/08/10/b.webp"}]}`)
	paths, err := parseProtectedImagePaths(body)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := paths["2026/08/10/a.png"]; !ok {
		t.Fatalf("relative image path was not protected: %#v", paths)
	}
	if _, ok := paths["2026/08/10/b.webp"]; !ok {
		t.Fatalf("public image URL was not normalized: %#v", paths)
	}
	if !isProtectedImagePath("2026/08/10/a_thumbnail.png", paths) {
		t.Fatal("thumbnail of a protected image must remain protected")
	}
}

func TestNormalizeImagePathStripsImagesPrefix(t *testing.T) {
	for _, value := range []string{
		"/images/2026/08/10/a.png",
		"http://127.0.0.1:3005/images/2026/08/10/a.png",
		"images/2026/08/10/a.png",
	} {
		if got := normalizeImagePath(value); got != "2026/08/10/a.png" {
			t.Fatalf("normalizeImagePath(%q) = %q", value, got)
		}
	}
}

func TestDeleteSkipsCanvasReferencedImage(t *testing.T) {
	root := t.TempDir()
	rel := "2026/08/10/referenced.png"
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("image"), 0644); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Canvas-Internal-Secret") != "secret" {
			t.Fatalf("missing canvas authentication header")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"paths":["` + rel + `"]}`))
	}))
	defer server.Close()
	service := &ImageService{
		root: root,
		config: &config.Config{Image: config.ImageSettings{
			ReferenceProtectionURL:         server.URL,
			ReferenceProtectionSecret:      "secret",
			ReferenceProtectionCacheSecs:   60,
			ReferenceProtectionTimeoutSecs: 5,
		}},
	}
	removed, err := service.Delete(context.Background(), rel)
	if !errors.Is(err, ErrProtectedImage) {
		t.Fatalf("expected protected image error, got removed=%v err=%v", removed, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("protected image was deleted: %v", err)
	}
}
