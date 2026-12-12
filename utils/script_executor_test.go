package utils

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestValidateScriptSyntax(t *testing.T) {
	t.Cleanup(ResetScriptCompileCacheForTest)

	validCases := []string{
		`function subMod(input, clientType) { return input + "\n#ok"; }`,
		`const filterNode = (nodes, clientType) => nodes.filter(n => n.DelayTime > 0);`,
		`// comment only`,
	}
	for _, src := range validCases {
		if err := ValidateScriptSyntax(src); err != nil {
			t.Fatalf("expected valid script %q, got error: %v", src, err)
		}
	}

	invalidCases := []string{
		"",
		"   \t\n  ",
		`function subMod( { return;`,
		`<!DOCTYPE html><html><body>404 Not Found</body></html>`,
	}
	for _, src := range invalidCases {
		if err := ValidateScriptSyntax(src); err == nil {
			t.Fatalf("expected syntax error for %q, got nil", src)
		}
	}
}

func TestScriptCapabilityDetection(t *testing.T) {
	t.Cleanup(ResetScriptCompileCacheForTest)

	cases := []struct {
		name          string
		src           string
		wantSubMod    bool
		wantFilterNod bool
	}{
		{
			name:          "subMod only with filterNode mentioned in comment",
			src:           "// optional filterNode(nodes, clientType)\nfunction subMod(input, clientType) { return input; }",
			wantSubMod:    true,
			wantFilterNod: false,
		},
		{
			name:          "filterNode only",
			src:           "function filterNode(nodes, clientType) { return nodes; }",
			wantSubMod:    false,
			wantFilterNod: true,
		},
		{
			name:          "arrow const declarations",
			src:           "const subMod = (i) => i;\nconst filterNode = (n) => n;",
			wantSubMod:    true,
			wantFilterNod: true,
		},
		{
			name:          "IIFE assigning globalThis",
			src:           "(() => { globalThis.filterNode = function(nodes) { return nodes; }; })();",
			wantSubMod:    false,
			wantFilterNod: true,
		},
		{
			name:          "bracket global assignment",
			src:           `this["subMod"] = function(s) { return s; };`,
			wantSubMod:    true,
			wantFilterNod: false,
		},
		{
			name:          "local variable inside helper does not leak",
			src:           `function helper() { const filterNode = 1; return filterNode; } function subMod(i) { return i; }`,
			wantSubMod:    true,
			wantFilterNod: false,
		},
		{
			name:          "dynamic defineProperty fallback",
			src:           `Object.defineProperty(globalThis, "filterNode", { value: (n) => n });`,
			wantSubMod:    false,
			wantFilterNod: true,
		},
		{
			name:          "syntax error returns false",
			src:           `function filterNode( {`,
			wantSubMod:    false,
			wantFilterNod: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ScriptHasSubMod(tc.src); got != tc.wantSubMod {
				t.Fatalf("ScriptHasSubMod = %v, want %v", got, tc.wantSubMod)
			}
			if got := ScriptHasFilterNode(tc.src); got != tc.wantFilterNod {
				t.Fatalf("ScriptHasFilterNode = %v, want %v", got, tc.wantFilterNod)
			}
		})
	}
}

func TestRunScriptAndFilterTimeout(t *testing.T) {
	t.Cleanup(ResetScriptCompileCacheForTest)
	origTimeout := ScriptExecTimeout
	ScriptExecTimeout = 50 * time.Millisecond
	t.Cleanup(func() { ScriptExecTimeout = origTimeout })

	t.Run("RunScript infinite loop inside subMod", func(t *testing.T) {
		start := time.Now()
		_, err := RunScript(`function subMod(input) { while (true) {} }`, "proxies: []", "clash")
		elapsed := time.Since(start)
		if !errors.Is(err, ErrScriptTimeout) {
			t.Fatalf("expected ErrScriptTimeout, got: %v", err)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("timeout took too long: %v", elapsed)
		}
	})

	t.Run("RunScript top-level infinite loop", func(t *testing.T) {
		_, err := RunScript(`while (true) {} function subMod(i) { return i; }`, "proxies: []", "clash")
		if !errors.Is(err, ErrScriptTimeout) {
			t.Fatalf("expected ErrScriptTimeout for top-level loop, got: %v", err)
		}
	})

	t.Run("RunNodeFilterScript infinite loop inside filterNode", func(t *testing.T) {
		_, err := RunNodeFilterScript(`function filterNode(nodes) { while (true) {} }`, []byte(`[{"Name":"n1"}]`), "clash")
		if !errors.Is(err, ErrScriptTimeout) {
			t.Fatalf("expected ErrScriptTimeout, got: %v", err)
		}
	})

	t.Run("RunNodeFilterScript top-level infinite loop", func(t *testing.T) {
		_, err := RunNodeFilterScript(`while (true) {} function filterNode(n) { return n; }`, []byte(`[{"Name":"n1"}]`), "clash")
		if !errors.Is(err, ErrScriptTimeout) {
			t.Fatalf("expected ErrScriptTimeout for top-level loop, got: %v", err)
		}
	})
}

func TestRunScriptReturnValidationAndConsole(t *testing.T) {
	t.Cleanup(ResetScriptCompileCacheForTest)

	invalidReturns := []struct {
		name string
		src  string
	}{
		{"undefined implicit", `function subMod(input) { }`},
		{"explicit undefined", `function subMod(input) { return undefined; }`},
		{"null", `function subMod(input) { return null; }`},
		{"number", `function subMod(input) { return 42; }`},
		{"boolean", `function subMod(input) { return true; }`},
		{"object", `function subMod(input) { return { a: 1 }; }`},
		{"array", `function subMod(input) { return ["a"]; }`},
	}

	for _, tc := range invalidReturns {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RunScript(tc.src, "proxies: []", "clash")
			if err == nil {
				t.Fatalf("expected error for %s return, got %q", tc.name, got)
			}
		})
	}

	t.Run("valid string return with polyfills and console", func(t *testing.T) {
		script := `
			function subMod(input, clientType) {
				console.log("percent %s %d", clientType, undefined, null);
				console.info("info");
				console.warn("warn");
				console.error("err");
				if (!input.startsWith("port:")) {
					return "bad";
				}
				const pairs = Object.entries({ k: clientType });
				return input + "\n#client=" + pairs[0][1];
			}
		`
		got, err := RunScript(script, "port: 7890", "clash")
		if err != nil {
			t.Fatalf("RunScript failed: %v", err)
		}
		if got != "port: 7890\n#client=clash" {
			t.Fatalf("got %q, want %q", got, "port: 7890\n#client=clash")
		}
	})

	t.Run("missing subMod fast-returns without VM", func(t *testing.T) {
		_, err := RunScript(`function filterNode(n) { return n; }`, "port: 7890", "clash")
		if err == nil || !strings.Contains(err.Error(), "subMod function not found") {
			t.Fatalf("expected subMod not found error, got: %v", err)
		}
	})
}

func TestRunNodeFilterScriptReturnValidation(t *testing.T) {
	t.Cleanup(ResetScriptCompileCacheForTest)
	input := []byte(`[{"Name":"HK-1","DelayTime":50},{"Name":"US-1","DelayTime":500}]`)

	invalidReturns := []struct {
		name string
		src  string
	}{
		{"undefined implicit", `function filterNode(nodes) { }`},
		{"null", `function filterNode(nodes) { return null; }`},
		{"object", `function filterNode(nodes) { return { ok: true }; }`},
		{"string", `function filterNode(nodes) { return "[]"; }`},
		{"number", `function filterNode(nodes) { return 1; }`},
		{"boolean", `function filterNode(nodes) { return false; }`},
	}

	for _, tc := range invalidReturns {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RunNodeFilterScript(tc.src, input, "clash")
			if err == nil {
				t.Fatalf("expected error for %s return, got %s", tc.name, string(got))
			}
		})
	}

	t.Run("explicit empty array allowed", func(t *testing.T) {
		got, err := RunNodeFilterScript(`function filterNode(nodes) { return []; }`, input, "clash")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if string(got) != "[]" {
			t.Fatalf("got %s, want []", string(got))
		}
	})

	t.Run("valid filtered array", func(t *testing.T) {
		got, err := RunNodeFilterScript(`function filterNode(nodes, ct) { return nodes.filter(n => n.DelayTime < 100); }`, input, "clash")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		var out []map[string]any
		if err := json.Unmarshal(got, &out); err != nil {
			t.Fatalf("unmarshal output: %v", err)
		}
		if len(out) != 1 || out[0]["Name"] != "HK-1" {
			t.Fatalf("unexpected filtered output: %s", string(got))
		}
	})
}

func TestScriptCompileCacheBoundedAndConcurrent(t *testing.T) {
	ResetScriptCompileCacheForTest()
	t.Cleanup(ResetScriptCompileCacheForTest)

	for i := 0; i < scriptCompileCacheMax+40; i++ {
		src := fmt.Sprintf(`function subMod(s) { return s + "-%d"; }`, i)
		if err := ValidateScriptSyntax(src); err != nil {
			t.Fatalf("compile script %d failed: %v", i, err)
		}
	}

	compiledScripts.mu.RLock()
	size := len(compiledScripts.entries)
	compiledScripts.mu.RUnlock()
	if size > scriptCompileCacheMax {
		t.Fatalf("compile cache size = %d, exceeds max %d", size, scriptCompileCacheMax)
	}

	script := `
		function filterNode(nodes, clientType) {
			return nodes.filter(n => n.Name.includes("HK"));
		}
		function subMod(input, clientType) {
			return input + ":" + clientType;
		}
	`
	nodesJSON := []byte(`[{"Name":"HK-01"},{"Name":"JP-01"}]`)

	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for iter := 0; iter < 5; iter++ {
				if !ScriptHasFilterNode(script) || !ScriptHasSubMod(script) {
					errCh <- fmt.Errorf("goroutine %d capability mismatch", id)
					return
				}
				out, err := RunScript(script, "yaml", "clash")
				if err != nil || out != "yaml:clash" {
					errCh <- fmt.Errorf("goroutine %d RunScript = (%q, %v)", id, out, err)
					return
				}
				filtered, err := RunNodeFilterScript(script, nodesJSON, "clash")
				if err != nil || !strings.Contains(string(filtered), "HK-01") || strings.Contains(string(filtered), "JP-01") {
					errCh <- fmt.Errorf("goroutine %d RunNodeFilterScript = (%s, %v)", id, string(filtered), err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
