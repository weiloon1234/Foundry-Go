package http

import (
	"context"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func assetFixture() fstest.MapFS {
	modified := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	return fstest.MapFS{
		"index.html":               {Data: []byte("<main>SPA shell</main>"), ModTime: modified},
		"site.css":                 {Data: []byte("abcdefghij"), ModTime: modified},
		"docs/index.html":          {Data: []byte("documentation"), ModTime: modified},
		"empty":                    {Mode: fs.ModeDir},
		"unknown.bin":              {Data: []byte("binary")},
		".env":                     {Data: []byte("PRIVATE")},
		"nested/.secret":           {Data: []byte("PRIVATE")},
		".well-known/security.txt": {Data: []byte("Contact: hello@example.test")},
	}
}
func assetsForTest(t *testing.T, config AssetsConfig) *Assets {
	t.Helper()
	assets, err := OpenAssets(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := assets.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return assets
}
func TestAssetsServeNativeRangesIndexesAndMedia(t *testing.T) {
	assets := assetsForTest(t, DefaultAssetsConfig(FilesystemAssets(assetFixture())))
	mount := assets.Mount("assets", "/assets")
	router, err := NewRouter(mount.Register())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, header, value string
		status                      int
		body, media, location       string
	}{
		{"GET", "/assets/site.css", "", "", 200, "abcdefghij", "text/css; charset=utf-8", ""},
		{"HEAD", "/assets/site.css", "", "", 200, "", "text/css; charset=utf-8", ""},
		{"GET", "/assets/site.css", "Range", "bytes=2-5", 206, "cdef", "text/css; charset=utf-8", ""},
		{"GET", "/assets/site.css", "If-Modified-Since", "Thu, 02 Jan 2020 03:04:05 GMT", 304, "", "", ""},
		{"GET", "/assets/", "", "", 200, "<main>SPA shell</main>", "text/html; charset=utf-8", ""},
		{"GET", "/assets/docs/", "", "", 200, "documentation", "text/html; charset=utf-8", ""},
		{"GET", "/assets/docs?lang=en", "", "", 308, "", "", "/assets/docs/?lang=en"},
		{"GET", "/assets/site.css/", "", "", 308, "", "", "/assets/site.css"},
		{"GET", "/assets/unknown.bin", "", "", 200, "binary", "application/octet-stream", ""},
		{"GET", "/assets/missing.js", "", "", 404, "", "application/json", ""},
		{"GET", "/assets/empty/", "", "", 404, "", "application/json", ""},
		{"GET", "/assets/.env", "", "", 404, "", "application/json", ""},
		{"GET", "/assets/nested/.secret", "", "", 404, "", "application/json", ""},
		{"GET", "/assets/.well-known/security.txt", "", "", 200, "Contact: hello@example.test", "text/plain; charset=utf-8", ""},
	} {
		t.Run(tc.method+tc.path+tc.header, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.header != "" {
				request.Header.Set(tc.header, tc.value)
			}
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)
			if recorder.Code != tc.status {
				t.Fatal(recorder.Code, recorder.Body.String())
			}
			if tc.status < 300 || tc.status == 304 {
				if recorder.Body.String() != tc.body {
					t.Fatal("body", recorder.Body.String())
				}
			}
			if tc.media != "" && recorder.Header().Get("Content-Type") != tc.media {
				t.Fatal("media", recorder.Header())
			}
			if recorder.Header().Get("Location") != tc.location || strings.Contains(recorder.Body.String(), "PRIVATE") {
				t.Fatal("redirect or hidden file", recorder.Header())
			}
			if tc.status < 300 && recorder.Header().Get("Cache-Control") != "no-cache" {
				t.Fatal("cache policy missing")
			}
		})
	}
	if len(router.Endpoints()) != 0 {
		t.Fatal("static boundary invented a DTO")
	}
	info := router.Routes()[0]
	if info.Assets == nil || info.Assets.Fallback || !info.Assets.File.Seekable || info.Assets.Prefix != "/assets" {
		t.Fatal(info)
	}
	info.Assets.File.MediaTypes[0] = "changed"
	if router.Routes()[0].Assets.File.MediaTypes[0] == "changed" {
		t.Fatal("metadata not owned")
	}
}

func TestAssetPathsAndConfigSnapshots(t *testing.T) {
	config := DefaultAssetsConfig(FilesystemAssets(assetFixture()))
	assets := assetsForTest(t, config)
	config.Media[".css"] = "image/png"
	if assets.config.media("site.css") != "text/css; charset=utf-8" {
		t.Fatal("caller mutated asset config")
	}
	mount := assets.Mount("web.files", "/files")
	for name, want := range map[AssetPath]string{"": "/files/", "docs/": "/files/docs/", "Résumé notes.css": "/files/R%C3%A9sum%C3%A9%20notes.css"} {
		got, err := mount.URL(name)
		if err != nil || got != want {
			t.Fatal(got, want, err)
		}
	}
	for _, name := range []AssetPath{"/absolute", "../secret", "a/../secret", "a//b", "a\\b", "a/\x00b"} {
		if _, err := mount.URL(name); err == nil {
			t.Fatal("unsafe path accepted", name)
		}
	}
	for _, prefix := range []string{"", "files", "/files/", "/{wild}", "/a/..", "/a?x=y"} {
		if assets.Mount("web", prefix).Validate() == nil {
			t.Fatal("unsafe prefix", prefix)
		}
	}
	if _, err := NewRouter(mount.Register(), assets.Mount("web.files", "/other").Register()); err == nil {
		t.Fatal("duplicate asset ID accepted")
	}
	router, err := NewRouter(mount.Register())
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest("GET", "/files/%2e%2e/secret", nil))
	if recorder.Code == 200 {
		t.Fatal("traversal served")
	}
}

// A folder whose name starts with a dot has no spelling that a public mount or its SPA serves.
// The rule reads the name in the path, so a link with another name still leads into it.
func TestDotFolderHasNoServedSpelling(t *testing.T) {
	directory := t.TempDir()
	build := filepath.Join(directory, ".build", "admin")
	if err := os.MkdirAll(build, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{filepath.Join(directory, "index.html"): "public", filepath.Join(build, "index.html"): "portal"} {
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	public := assetsForTest(t, DefaultAssetsConfig(DirectoryAssets(directory)))
	portal := assetsForTest(t, DefaultAssetsConfig(DirectoryAssets(build)))
	router, err := NewRouter(public.Mount("public", "/").Register(), portal.Mount("portal", "/admin").Register())
	if err != nil {
		t.Fatal(err)
	}
	router, err = router.WithSPA("web", public, DefaultSPAConfig())
	if err != nil {
		t.Fatal(err)
	}
	answer := func(path string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("GET", path, nil)
		request.Header.Set("Accept", "text/html")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}
	for path, body := range map[string]string{"/": "public", "/orders": "public", "/admin/": "portal"} {
		if recorder := answer(path); recorder.Code != 200 || recorder.Body.String() != body {
			t.Fatal(path, recorder.Code, recorder.Body)
		}
	}
	for _, path := range []string{
		"/.build", "/.build/", "/.build/admin", "/.build/admin/", "/.build/admin/index.html", "/.build/missing",
		"/.Build/admin/index.html", "/.BUILD/ADMIN/INDEX.HTML", "/%2ebuild/admin/index.html", "/%2Ebuild/admin/", "/.%62uild/admin/index.html",
		"/.build%2Fadmin%2Findex.html", "/.build%2fadmin/index.html", "/%2ebuild%2fadmin/index.html",
		"//.build/admin/index.html", "/./.build/admin/index.html", "/x/../.build/admin/index.html", "/.build//admin/index.html",
	} {
		recorder := answer(path)
		if recorder.Code == 307 {
			recorder = answer(recorder.Header().Get("Location"))
		}
		if recorder.Code != 404 {
			t.Error("served", path, recorder.Code, recorder.Body)
		}
	}
	for _, path := range []string{"/%2e/.build/admin/index.html", "/x/%2e%2e/.build/admin/index.html", "/%2f.build/admin/index.html", "/.build%5cadmin%5cindex.html", "/.build%00/admin/index.html"} {
		if recorder := answer(path); recorder.Code != 400 {
			t.Error("not refused", path, recorder.Code, recorder.Body)
		}
	}
	if err := os.Symlink(filepath.Join(".build", "admin"), filepath.Join(directory, "link")); err != nil {
		t.Skip(err)
	}
	if recorder := answer("/link/index.html"); recorder.Code != 200 || recorder.Body.String() != "portal" {
		t.Error("link", recorder.Code, recorder.Body)
	}
}

func TestDirectoryAssetsNeedTheirFolderFromTheStart(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "public", "updates")
	config := DefaultAssetsConfig(DirectoryAssets(directory))
	if assets, err := OpenAssets(t.Context(), config); err == nil {
		_ = assets.Close(context.Background())
		t.Fatal("opened a missing folder")
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	router, err := NewRouter(assetsForTest(t, config).Mount("updates", "/updates").Register())
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{404, 200} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest("GET", "/updates/app.zip", nil))
		if recorder.Code != status {
			t.Fatal(recorder.Code, recorder.Body)
		}
		if err := os.WriteFile(filepath.Join(directory, "app.zip"), []byte("published"), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDirectoryAssetsConfineSymlinksAndRegularFiles(t *testing.T) {
	directory := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "ok.txt"), []byte("public"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("PRIVATE-EXTERNAL"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(directory, "escape.txt")); err != nil {
		t.Skip(err)
	}
	assets := assetsForTest(t, DefaultAssetsConfig(DirectoryAssets(directory)))
	router, err := NewRouter(assets.Mount("files", "/files").Register())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ok.txt", "escape.txt"} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest("GET", "/files/"+name, nil))
		if name == "ok.txt" {
			if recorder.Code != 200 || recorder.Body.String() != "public" {
				t.Fatal("local asset", recorder.Code)
			}
		} else if recorder.Code == 200 || strings.Contains(recorder.Body.String(), "PRIVATE") || strings.Contains(recorder.Body.String(), outside) {
			t.Fatal("root escaped", recorder.Code, recorder.Body.String())
		}
	}
}

// A name below a regular file, or too long for the filesystem, is a missing
// asset: the mount answers 404 and an SPA navigation still reaches the entry.
func TestDirectoryAssetsTreatUnopenableNamesAsMissing(t *testing.T) {
	directory := t.TempDir()
	for name, content := range map[string]string{"app.js": "console.log(1)", "index.html": "<main>shell</main>"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	assets := assetsForTest(t, DefaultAssetsConfig(DirectoryAssets(directory)))
	router, err := NewRouter(assets.Mount("files", "/files").Register())
	if err != nil {
		t.Fatal(err)
	}
	router, err = router.WithSPA("spa", assets, DefaultSPAConfig())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"app.js/x", strings.Repeat("a", 256)} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest("GET", "/files/"+name, nil))
		if recorder.Code != 404 || decodeFailure(t, recorder).Code != NotFound {
			t.Fatal("mount", len(name), recorder.Code, recorder.Body.String())
		}
		request := httptest.NewRequest("GET", "/"+name, nil)
		request.Header.Set("Accept", "text/html")
		recorder = httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		if recorder.Code != 200 || recorder.Body.String() != "<main>shell</main>" {
			t.Fatal("navigation", len(name), recorder.Code, recorder.Body.String())
		}
	}
}
