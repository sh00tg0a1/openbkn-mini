package gateway

import (
	"encoding/json"
	"fmt"
	"slices"
)

// Navigation studio leaves out in every mini: services mini does not run (BKN
// project, Trace, BKN Agent, object metrics), the graph explorer upgrade entry
// (enterprise only), and the execution factory (Professional edition) with the
// network workspace sections that list its functions, APIs, MCP tools and Skills.
var hiddenNavigation = []string{
	"bkn-project", "observability", "experience-agent", "metrics", "graph_explorer",
	"execution-factory", "execution-factory-lab", "functions", "apis", "mcp", "skills",
	// The lab's sandbox runtime entry repeats the one under the execution factory.
	"execution-factory-lab-sandbox-runtime",
}

// The local user only carries the permissions of the modules mini runs, so
// studio's own permission filter hides the rest of the console.
var basePermissions = []string{
	"knowledge-network:view", "knowledge-network:create", "knowledge-network:edit",
	"knowledge-network:delete", "knowledge-network:import", "knowledge-network:export",
	"knowledge-network:preview", "knowledge-network:concept-group:view",
	"catalog:view_detail", "catalog:create", "catalog:modify", "catalog:delete",
	"catalog:task_manage", "catalog:resource_manage", "resource:view_detail",
}

// There is no login in mini: leave the licence, account and sign-out entries
// (and the divider above sign-out) out of the user menu.
const userMenuScript = `(function () {
  var menu = ".ant-dropdown-menu:has(.console-user-menu-version) > ";
  var hidden = ["subscription", "account", "logout"].map(function (key) {
    return menu + 'li[data-menu-id$="-' + key + '"]';
  });
  hidden.push(menu + 'li.ant-dropdown-menu-item-divider:has(+ li[data-menu-id$="-logout"])');
  var style = document.createElement("style");
  style.textContent = hidden.join(",\n") + " { display: none !important; }";
  document.head.appendChild(style);
})();
`

type studioUser struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	IsAdmin      bool     `json:"isAdmin"`
	IsSuperAdmin bool     `json:"isSuperAdmin"`
	Roles        []string `json:"roles"`
	Permissions  []string `json:"permissions"`
}

type studioRuntime struct {
	// Hosted mode turns off studio's OAuth gate, for mini without a login.
	// Left out, studio signs the user in and reads their permissions itself.
	Mode             string         `json:"mode,omitempty"`
	HiddenNavigation []string       `json:"hiddenNavigation"`
	Features         map[string]any `json:"features,omitempty"`
	CurrentUser      *studioUser    `json:"currentUser,omitempty"`
}

// safeHiddenNavigation are entries that a signed-in administrator's
// permissions would show, for services mini does not run: models are set in
// models.json rather than model management, built-in agent config needs
// bkn-agent, and audit logs need agent-observability / Trace.
var safeHiddenNavigation = []string{
	"model-resource-management", "model-statistics",
	"agent-config", "log-management",
}

// studioConfigJS is studio's config.js: its runtime settings and the user
// menu style.
func studioConfigJS(opts Options) string {
	rt := studioRuntime{HiddenNavigation: append([]string{}, hiddenNavigation...)}
	if opts.Safe {
		rt.HiddenNavigation = append(rt.HiddenNavigation, safeHiddenNavigation...)
	} else {
		rt.Mode = "hosted"
		rt.CurrentUser = &studioUser{
			ID:          "266c6a42-6131-4d62-8f39-853e7093701c",
			Name:        "admin",
			Roles:       []string{},
			Permissions: slices.Concat(basePermissions, opts.Permissions),
		}
	}
	rt.Features = opts.Features
	rt.HiddenNavigation = slices.DeleteFunc(rt.HiddenNavigation, func(key string) bool {
		return slices.Contains(opts.Shown, key)
	})
	data, err := json.MarshalIndent(rt, "", "  ")
	if err != nil {
		panic(err) // plain data: cannot fail
	}
	js := fmt.Sprintf("window.__BKN_STUDIO_RUNTIME__ = %s;\n", data)
	if opts.Safe {
		return js // the account and sign-out entries are real
	}
	return js + userMenuScript
}
