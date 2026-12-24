// Package argocdbootstrap holds no Go code: this test runs
// application-health.lua the way Argo CD v3.6 runs a health customization
// (util/lua/lua.go: gopher-lua, open libs skipped except package, base and
// table, the object decoded into the global obj), so the sync waves' gate can
// be checked without a cluster.
package argocdbootstrap

import (
	"encoding/json"
	"os"
	"testing"

	lua "github.com/yuin/gopher-lua"
)

func decodeValue(l *lua.LState, value any) lua.LValue {
	switch v := value.(type) {
	case bool:
		return lua.LBool(v)
	case float64:
		return lua.LNumber(v)
	case string:
		return lua.LString(v)
	case []any:
		arr := l.CreateTable(len(v), 0)
		for _, item := range v {
			arr.Append(decodeValue(l, item))
		}
		return arr
	case map[string]any:
		tbl := l.CreateTable(0, len(v))
		for key, item := range v {
			tbl.RawSetH(lua.LString(key), decodeValue(l, item))
		}
		return tbl
	}
	return lua.LNil
}

func health(t *testing.T, script, app string) (status, message string) {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(app), &obj); err != nil {
		t.Fatalf("bad test object: %v", err)
	}
	l := lua.NewState(lua.Options{SkipOpenLibs: true})
	defer l.Close()
	for _, lib := range []struct {
		n string
		f lua.LGFunction
	}{{lua.LoadLibName, lua.OpenPackage}, {lua.BaseLibName, lua.OpenBase}, {lua.TabLibName, lua.OpenTable}} {
		if err := l.CallByParam(lua.P{Fn: l.NewFunction(lib.f), Protect: true}, lua.LString(lib.n)); err != nil {
			t.Fatal(err)
		}
	}
	l.SetGlobal("obj", decodeValue(l, obj))
	if err := l.DoString(script); err != nil {
		t.Fatalf("lua: %v", err)
	}
	hs, ok := l.Get(-1).(*lua.LTable)
	if !ok {
		t.Fatalf("lua returned %s, want a table", l.Get(-1).Type())
	}
	return lua.LVAsString(hs.RawGetString("status")), lua.LVAsString(hs.RawGetString("message"))
}

func TestApplicationHealth(t *testing.T) {
	b, err := os.ReadFile("application-health.lua")
	if err != nil {
		t.Fatal(err)
	}
	script := string(b)
	for _, c := range []struct {
		name, app, status, message string
	}{
		{"no status yet", `{}`, "Progressing", ""},
		{"no health yet", `{"status":{"sync":{"status":"Synced"}}}`, "Progressing", ""},
		{"healthy before any sync", `{"status":{"health":{"status":"Healthy"}}}`, "Progressing", "not synced yet"},
		// The end-of-K5 gate's case: right after the sync, the Jobs not yet
		// in Argo CD's cache are left out of the health, so the child is
		// Healthy while OutOfSync, and the root moved on.
		{"healthy but out of sync", `{"status":{"health":{"status":"Healthy"},"sync":{"status":"OutOfSync"}}}`, "Progressing", "not synced yet"},
		{"healthy, sync unknown", `{"status":{"health":{"status":"Healthy"},"sync":{"status":"Unknown"}}}`, "Progressing", "not synced yet"},
		{"healthy, synced, a sync running", `{"status":{"health":{"status":"Healthy"},"sync":{"status":"Synced"},"operationState":{"phase":"Running"}}}`, "Progressing", "sync Running"},
		{"healthy, synced, sync terminating", `{"status":{"health":{"status":"Healthy"},"sync":{"status":"Synced"},"operationState":{"phase":"Terminating"}}}`, "Progressing", "sync Terminating"},
		{"healthy, synced, last sync failed", `{"status":{"health":{"status":"Healthy"},"sync":{"status":"Synced"},"operationState":{"phase":"Failed","message":"one or more objects failed to apply"}}}`, "Degraded", "last sync Failed: one or more objects failed to apply"},
		{"healthy, synced, last sync succeeded", `{"status":{"health":{"status":"Healthy"},"sync":{"status":"Synced"},"operationState":{"phase":"Succeeded"}}}`, "Healthy", ""},
		{"healthy, synced, no operation", `{"status":{"health":{"status":"Healthy","message":"ok"},"sync":{"status":"Synced"}}}`, "Healthy", "ok"},
		{"jobs still running", `{"status":{"health":{"status":"Progressing","message":"Job running"},"sync":{"status":"Synced"},"operationState":{"phase":"Succeeded"}}}`, "Progressing", "Job running"},
		{"degraded", `{"status":{"health":{"status":"Degraded","message":"Job failed"},"sync":{"status":"Synced"}}}`, "Degraded", "Job failed"},
		{"missing", `{"status":{"health":{"status":"Missing"},"sync":{"status":"OutOfSync"}}}`, "Missing", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, message := health(t, script, c.app)
			if status != c.status || message != c.message {
				t.Errorf("got %q %q, want %q %q", status, message, c.status, c.message)
			}
		})
	}
}
