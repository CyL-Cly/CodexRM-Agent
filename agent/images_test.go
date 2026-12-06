package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM-Agent/internal/appserver"
)

func TestReadImageChunksAndRelativePaths(t *testing.T) {
	root := t.TempDir()
	a := &Agent{cfg: Config{Cwd: root}}
	png, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aA3sAAAAASUVORK5CYII=")
	data := append(png, bytes.Repeat([]byte{0}, attachmentChunkSize+1)...)
	path := filepath.Join(root, "图片.png")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{path, "图片.png"} {
		var got []byte
		version := ""
		for offset := int64(0); offset < int64(len(data)); {
			result, err := a.readImage(map[string]any{"path": source, "offset": float64(offset), "version": version})
			if err != nil {
				t.Fatal(err)
			}
			value := result.(map[string]any)
			file := value["file"].(map[string]any)
			if file["mimeType"] != "image/png" || file["size"] != int64(len(data)) {
				t.Fatal(file)
			}
			version = file["version"].(string)
			chunk, err := base64.StdEncoding.DecodeString(value["data"].(string))
			if err != nil || len(chunk) > attachmentChunkSize {
				t.Fatal("invalid chunk", err)
			}
			got = append(got, chunk...)
			offset = value["offset"].(int64)
		}
		if !bytes.Equal(got, data) {
			t.Fatal("image changed in transit")
		}
	}
	if _, err := a.readImage(map[string]any{"path": path, "offset": float64(0), "version": "stale"}); err == nil {
		t.Fatal("accepted changed file")
	}
}

func TestReadImageRejectsOtherFilesAndInvalidOffsets(t *testing.T) {
	root := t.TempDir()
	a := &Agent{cfg: Config{Cwd: root}}
	text := filepath.Join(root, "fake.png")
	if err := os.WriteFile(text, []byte("private text, not an image"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", text, root, "missing.png", `\\host\share\image.png`, "//host/share/image.png"} {
		if _, err := a.readImage(map[string]any{"path": path, "offset": float64(0)}); err == nil {
			t.Fatalf("accepted %q", path)
		}
	}
	png, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aA3sAAAAASUVORK5CYII=")
	if err := os.WriteFile(text, png, 0600); err != nil {
		t.Fatal(err)
	}
	for _, offset := range []any{-1.0, 0.5, float64(len(png) + 1), "0"} {
		if _, err := a.readImage(map[string]any{"path": text, "offset": offset}); err == nil {
			t.Fatalf("accepted offset %v", offset)
		}
	}
	large := filepath.Join(root, "large.png")
	f, err := os.Create(large)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(attachmentMaxSize + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := a.readImage(map[string]any{"path": large, "offset": float64(0)}); err == nil {
		t.Fatal("accepted oversized image")
	}
}

func TestRelayHistoryImageScope(t *testing.T) {
	workspace, artifacts, outside := t.TempDir(), t.TempDir(), t.TempDir()
	artifacts, err := filepath.EvalSymlinks(artifacts)
	if err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(workspace, "agent-state")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	const png64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aA3sAAAAASUVORK5CYII="
	png, _ := base64.StdEncoding.DecodeString(png64)
	qr := filepath.Join(artifacts, "agent pair.png")
	unrelated := filepath.Join(outside, "outside.png")
	for _, path := range []string{
		filepath.Join(workspace, "preview.png"), filepath.Join(workspace, "unlisted.png"), filepath.Join(workspace, "generated.png"),
		filepath.Join(private, "secret.png"), qr, unrelated,
	} {
		if err := os.WriteFile(path, png, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(workspace, "fake.png"), []byte("not a picture"), 0600); err != nil {
		t.Fatal(err)
	}
	mock, err := appserver.StartMock("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer mock.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	app, err := appserver.Dial(ctx, "ws://"+mock.Addr)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	start := func(cwd string) string {
		t.Helper()
		result, err := app.Call(ctx, "thread/start", map[string]any{"cwd": cwd})
		var data struct{ Thread struct{ ID string } }
		if err != nil || json.Unmarshal(result, &data) != nil || data.Thread.ID == "" {
			t.Fatalf("thread/start: %s, %v", result, err)
		}
		return data.Thread.ID
	}
	thread, differentThread := start(workspace), start(outside)
	// Even when arbitrary direct file management is allowed, the relay is restricted.
	a := &Agent{cfg: Config{Cwd: workspace, DataDir: private, AllowFileManagement: true}}
	add := func(item assistantFileItem) { a.mentionedFiles.addItem(thread, item) }
	add(assistantFileItem{Type: "userMessage", Text: "![unlisted](unlisted.png)"})
	add(assistantFileItem{Type: "agentMessage", Text: "![preview](./preview.png)\n\n![QR](<sandbox:" + filepath.ToSlash(qr) + ">)\n\n" +
		"![outside](<" + filepath.ToSlash(unrelated) + ">)\n\n![not an image](fake.png)\n\n![state](agent-state/secret.png)"})
	add(assistantFileItem{Type: "imageGeneration", SavedPath: "generated.png"})
	if a.mentionedFiles.contains(thread, "generated.png") {
		t.Fatal("structured image metadata granted an ordinary file download")
	}
	request := func(thread, path, scope string) (any, error) {
		return a.readRelayHistoryImage(ctx, app, map[string]any{"threadId": thread, "path": path, "scope": scope, "cwd": outside, "offset": float64(0)}, artifacts)
	}
	for _, path := range []string{"./preview.png", qr, "generated.png"} {
		got, err := request(thread, path, "")
		if err != nil || got.(map[string]any)["data"] != png64 {
			t.Fatalf("read %s = %v, %v", path, got, err)
		}
	}
	for _, req := range []struct{ thread, path, scope string }{
		{thread, "unlisted.png", ""}, {thread, "preview.png", "computer"}, {differentThread, "preview.png", ""}, {differentThread, qr, ""},
		{thread, "fake.png", ""}, {thread, unrelated, ""}, {thread, "agent-state/secret.png", ""}, {thread, "a/../preview.png", ""},
	} {
		if got, err := request(req.thread, req.path, req.scope); err == nil || got != nil {
			t.Fatalf("relayed unauthorized image %+v: %v, %v", req, got, err)
		}
	}
	t.Run("symlink does not escape output root", func(t *testing.T) {
		alias := filepath.Join(artifacts, "alias.png")
		if err := os.Symlink(unrelated, alias); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		add(assistantFileItem{Type: "agentMessage", Text: "![alias](<sandbox:" + filepath.ToSlash(alias) + ">)"})
		if _, err := request(thread, alias, ""); err == nil {
			t.Fatal("relayed a symlink")
		}
	})
}
