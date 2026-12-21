package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/ssimpson89/shale/internal/app"
)

func connectMCP(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := server.Connect(t.Context(), st, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func callMCP(t *testing.T, session *mcp.ClientSession, name string, args any, wantError bool, want string) {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) == 0 {
		t.Fatal("empty response")
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if result.IsError != wantError || !strings.Contains(text, want) {
		t.Fatalf("%s: error %v, result %q", name, result.IsError, text)
	}
}

func TestMCPReadOnly(t *testing.T) {
	dir := project(t, readYML)
	session := connectMCP(t, projectServer(dir, app.Settings{}, false, false))
	list, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 2 {
		t.Fatalf("tools: %v", list.Tools)
	}
	for _, tool := range list.Tools {
		if !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s is not read-only", tool.Name)
		}
	}
	callMCP(t, session, "shale_check", nil, true, "shale check --fix")
	callMCP(t, session, "shale_show", map[string]string{"variant": "default"}, false, "community.proxmox")
	callMCP(t, session, "shale_show", map[string]string{"variant": "missing"}, true, "unknown variant")
	if _, err := os.Stat(filepath.Join(dir, ".shale")); !os.IsNotExist(err) {
		t.Fatal("read-only tools created .shale")
	}
	writeLock(t, filepath.Join(dir, "shale.lock"), freshLock(mustOpen(t, dir).File))
	callMCP(t, session, "shale_check", nil, false, "ok    shale.lock")
}

func TestMCPBuildRequiresCurrentLockAndRunsTests(t *testing.T) {
	buildEnv(t)
	s, err := appSettings(newRootCmd(), "")
	if err != nil {
		t.Fatal(err)
	}
	dir := lockedProjectYML(t, strings.Replace(twoVariantYML(), "legacy: {}", "legacy:\n    test: {commands: [false-test]}", 1))
	session := connectMCP(t, projectServer(dir, s, true, false))
	callMCP(t, session, "shale_build", map[string]string{"variant": "default"}, false, "sha256:feedbeef")
	callMCP(t, session, "shale_build", map[string]string{"variant": "legacy"}, true, "false-test")
	path := filepath.Join(dir, "shale.lock")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	callMCP(t, session, "shale_build", nil, true, "shale check --fix")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("MCP rewrote the lock")
	}
}

func TestMCPPreviewIsIndependentAndDoesNotWrite(t *testing.T) {
	f := useFakes(t)
	s, err := appSettings(newRootCmd(), "")
	if err != nil {
		t.Fatal(err)
	}
	dir := lockedProjectYML(t, twoVariantYML()+"system: {runtime: [rsync]}\n")
	before := mustOpen(t, dir)
	session := connectMCP(t, projectServer(dir, s, false, true))
	list, err := session.ListTools(t.Context(), nil)
	if err != nil || len(list.Tools) != 3 {
		t.Fatalf("tools: %v, %v", list, err)
	}
	for _, tool := range list.Tools {
		if tool.Name == "shale_build" {
			t.Error("preview enabled builds")
		}
	}
	callMCP(t, session, "shale_preview", previewInput{Edits: []previewEdit{{Op: "add", Kind: "system", Name: "rsync", Range: "1"}}}, true, "range is only valid")
	if len(f.touched) != 0 {
		t.Fatal(f.touched)
	}
	input := previewInput{Edits: []previewEdit{
		{Op: "remove", Name: "rsync", Variant: "legacy"},
		{Op: "add", Name: "requests", Kind: "python", Range: ">=2.32"},
		{Op: "update", Name: "*"},
	}}
	callMCP(t, session, "shale_preview", input, false, "exclude:")
	if len(f.opts) != 1 || !f.opts[0].RefreshSystem || !f.opts[0].PreviewOnly {
		t.Fatalf("resolve: %v", f.opts)
	}
	after := mustOpen(t, dir)
	if string(before.Text) != string(after.Text) || string(before.LockText) != string(after.LockText) {
		t.Fatal("preview changed project")
	}
	if _, err := os.Stat(filepath.Join(dir, ".shale")); !os.IsNotExist(err) {
		t.Fatal("preview created .shale")
	}
}

// One server session sees releases published between previews. Each preview
// still shares lookups across variants during its own resolution.
func TestMCPPreviewRefreshesMetadata(t *testing.T) {
	var release, galaxyCalls, pythonCalls atomic.Int32
	index := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := release.Load()
		switch r.URL.Path {
		case "/api/":
			fmt.Fprint(w, `{"available_versions":{"v3":"v3/"}}`)
		case "/api/v3/collections/ns/tools/versions/":
			galaxyCalls.Add(1)
			fmt.Fprintf(w, `{"data":[{"version":"1.0.%d","requires_ansible":">=2.20.%d"}]}`, v, v)
		case "/simple/ansible-core/":
			pythonCalls.Add(1)
			w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
			fmt.Fprintf(w, `{"files":[{"filename":"ansible_core-2.20.%d-py3-none-any.whl","url":"file.whl","hashes":{"sha256":"abcd"}}]}`, v)
		default:
			http.NotFound(w, r)
		}
	}))
	defer index.Close()
	dir := project(t, twoVariantYML()+fmt.Sprintf("galaxy:\n  servers: [{name: test, url: %s/api/}]\npython: {index: %s/simple}\n", index.URL, index.URL))
	useFakes(t)
	s, err := appSettings(newRootCmd(), "")
	if err != nil {
		t.Fatal(err)
	}
	s.Galaxy, s.PyPI = nil, nil // Keep the fake final resolver, use real metadata clients.
	session := connectMCP(t, projectServer(dir, s, false, true))
	for _, n := range []int32{1, 2} {
		release.Store(n)
		version := fmt.Sprintf("1.0.%d", n)
		callMCP(t, session, "shale_preview", previewInput{Edits: []previewEdit{{Op: "add", Name: "ns.tools", Range: version}}}, false, version)
	}
	if galaxyCalls.Load() != 2 || pythonCalls.Load() != 2 {
		t.Fatalf("Galaxy calls %d, Python calls %d", galaxyCalls.Load(), pythonCalls.Load())
	}
}
