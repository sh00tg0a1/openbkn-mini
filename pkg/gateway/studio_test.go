package gateway

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func parseStudioConfig(t *testing.T, js string) studioRuntime {
	t.Helper()
	const prefix = "window.__BKN_STUDIO_RUNTIME__ = "
	if !strings.HasPrefix(js, prefix) {
		t.Fatalf("config.js does not start with %q", prefix)
	}
	body := strings.TrimPrefix(js, prefix)
	end := strings.Index(body, "};\n")
	if end < 0 {
		t.Fatal("config.js has no end to the runtime object")
	}
	var rt studioRuntime
	if err := json.Unmarshal([]byte(body[:end+1]), &rt); err != nil {
		t.Fatalf("runtime object is not JSON: %v", err)
	}
	return rt
}

func TestStudioConfigHidesTheExecutionFactory(t *testing.T) {
	for _, safe := range []bool{false, true} {
		js := studioConfigJS(Options{Safe: safe})
		rt := parseStudioConfig(t, js)
		for _, key := range []string{"execution-factory", "execution-factory-lab", "functions", "apis", "mcp", "skills"} {
			if !slices.Contains(rt.HiddenNavigation, key) {
				t.Errorf("safe=%v: %s shown although mini does not run the execution factory", safe, key)
			}
		}
		if rt.CurrentUser != nil {
			for _, p := range rt.CurrentUser.Permissions {
				if strings.HasPrefix(p, "execution-factory") {
					t.Errorf("permission %s granted without an execution factory", p)
				}
			}
		}
	}
	if !strings.Contains(studioConfigJS(Options{}), "console-user-menu-version") {
		t.Error("user menu style missing")
	}
}

func TestStudioConfigWithSafeLeavesSignInToStudio(t *testing.T) {
	js := studioConfigJS(Options{Safe: true})
	rt := parseStudioConfig(t, js)
	if rt.Mode != "" || rt.CurrentUser != nil {
		t.Errorf("mode %q, user %v: studio must sign the user in itself", rt.Mode, rt.CurrentUser)
	}
	if strings.Contains(js, `"mode"`) || strings.Contains(js, `"currentUser"`) {
		t.Error("config.js sets mode or currentUser")
	}
	if strings.Contains(js, "console-user-menu-version") {
		t.Error("account and sign-out are hidden although they work")
	}
	for _, key := range []string{"bkn-project", "model-resource-management", "agent-config", "log-management"} {
		if !slices.Contains(rt.HiddenNavigation, key) {
			t.Errorf("%s shown although mini does not run it", key)
		}
	}
}

func TestStudioConfigShowsWhatTheCallerRuns(t *testing.T) {
	rt := parseStudioConfig(t, studioConfigJS(Options{Safe: true, Shown: []string{"bkn-project", "observability"}}))
	for _, key := range []string{"bkn-project", "observability"} {
		if slices.Contains(rt.HiddenNavigation, key) {
			t.Errorf("%s hidden although the caller runs it", key)
		}
	}
	for _, key := range []string{"experience-agent", "model-resource-management"} {
		if !slices.Contains(rt.HiddenNavigation, key) {
			t.Errorf("%s shown although nobody asked for it", key)
		}
	}
}

// A build that runs the execution factory gives the local user its
// permissions and sets studio's switches for it; mini on its own does neither.
func TestStudioConfigTakesTheCallersPermissionsAndFeatures(t *testing.T) {
	features := map[string]any{"executionFactoryLab": map[string]any{"function": false}}
	rt := parseStudioConfig(t, studioConfigJS(Options{
		Permissions: []string{"execution-factory:tool:view"}, Features: features,
	}))
	if !slices.Contains(rt.CurrentUser.Permissions, "execution-factory:tool:view") ||
		!slices.Contains(rt.CurrentUser.Permissions, "knowledge-network:view") {
		t.Errorf("permissions = %v, want mini's and the caller's", rt.CurrentUser.Permissions)
	}
	if lab, _ := rt.Features["executionFactoryLab"].(map[string]any); lab["function"] != false {
		t.Errorf("features = %v, want the caller's", rt.Features)
	}
	plain := parseStudioConfig(t, studioConfigJS(Options{}))
	if plain.Features != nil || slices.ContainsFunc(plain.CurrentUser.Permissions, func(p string) bool {
		return strings.HasPrefix(p, "execution-factory")
	}) {
		t.Errorf("mini alone sets features %v or execution factory permissions", plain.Features)
	}
}
