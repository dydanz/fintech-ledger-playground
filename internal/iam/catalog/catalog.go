// Package catalog lists every user-facing API route and console page as an
// access entry (spec/2026-12-05 TRD - IAM §6.3). It's the source of truth
// for iam.access: iam-api syncs it at startup, and each service's route-walk
// test (plan M2.3) fails if a route has no entry or an entry has no route.
//
// An entry's Roles are granted when the entry first appears in the
// database; after that, grants are managed through the admin API. The
// super-admin role is granted every entry and is never listed here.
package catalog

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

type Kind string

const (
	API     Kind = "api"     // a route checked by the guard
	Page    Kind = "page"    // a console page (the menu; its data is protected by its Needs)
	Public  Kind = "public"  // no login needed; not stored
	Proxied Kind = "proxied" // the console relays it; the upstream service checks it; not stored
)

// Web is the service of the console's pages (the SPA in web/).
const Web = "web"

// Seed roles that entries may list (migration 009).
var knownRoles = []string{"customer", "ops-viewer", "auditor", "iam-admin"}

type Entry struct {
	Code        string
	Kind        Kind
	Service     string
	Method      string // API, Public and Proxied routes of a Go service; "" for web
	Path        string // the Gin route as registered (c.FullPath()), or the SPA route
	Description string
	Needs       []string // Page only: the API codes the page calls
	Roles       []string // granted when the entry is first inserted
}

// Stored reports whether the entry is a row in iam.access.
func (e Entry) Stored() bool { return e.Kind == API || e.Kind == Page }

var (
	customer = []string{"customer"}
	ops      = []string{"ops-viewer"}
	iamRead  = []string{"auditor", "iam-admin"}
	iamAdmin = []string{"iam-admin"}
)

var all = withConsoleIAMProxies(base)

var base = []Entry{
	// iam-api (internal/api/router.go)
	{Code: "auth.register", Kind: Public, Service: "iam-api", Method: "POST", Path: "/api/v1/auth/register", Description: "Register an account"},
	{Code: "auth.login", Kind: Public, Service: "iam-api", Method: "POST", Path: "/api/v1/auth/login", Description: "Log in"},
	{Code: "iam.session.logout", Kind: API, Service: "iam-api", Method: "POST", Path: "/api/v1/auth/logout", Description: "Log out", Roles: customer},
	{Code: "iam.profile.read", Kind: API, Service: "iam-api", Method: "GET", Path: "/api/v1/users/profile", Description: "Read your profile", Roles: customer},
	{Code: "iam.profile.update", Kind: API, Service: "iam-api", Method: "PUT", Path: "/api/v1/users/profile", Description: "Change your name and bio", Roles: customer},
	{Code: "iam.password.change", Kind: API, Service: "iam-api", Method: "PUT", Path: "/api/v1/users/password", Description: "Change your password", Roles: customer},
	{Code: "iam.me.read", Kind: API, Service: "iam-api", Method: "GET", Path: "/api/v1/iam/me", Description: "Your groups, roles, access and session", Roles: customer},
	// The admin API (TRD §8): auditors read, IAM admins read and change.
	{Code: "iam.users.list", Kind: API, Service: "iam-api", Method: "GET", Path: "/api/v1/iam/users", Description: "List users", Roles: iamRead},
	{Code: "iam.users.get", Kind: API, Service: "iam-api", Method: "GET", Path: "/api/v1/iam/users/:id", Description: "A user, their groups and where each access comes from", Roles: iamRead},
	{Code: "iam.users.disable", Kind: API, Service: "iam-api", Method: "POST", Path: "/api/v1/iam/users/:id/disable", Description: "Disable a user and end their sessions", Roles: iamAdmin},
	{Code: "iam.users.enable", Kind: API, Service: "iam-api", Method: "POST", Path: "/api/v1/iam/users/:id/enable", Description: "Enable a disabled user", Roles: iamAdmin},
	{Code: "iam.users.revoke_sessions", Kind: API, Service: "iam-api", Method: "POST", Path: "/api/v1/iam/users/:id/sessions/revoke", Description: "End every session of a user", Roles: iamAdmin},
	{Code: "iam.groups.list", Kind: API, Service: "iam-api", Method: "GET", Path: "/api/v1/iam/groups", Description: "List groups", Roles: iamRead},
	{Code: "iam.groups.create", Kind: API, Service: "iam-api", Method: "POST", Path: "/api/v1/iam/groups", Description: "Create a group", Roles: iamAdmin},
	{Code: "iam.groups.get", Kind: API, Service: "iam-api", Method: "GET", Path: "/api/v1/iam/groups/:id", Description: "A group, its members and roles", Roles: iamRead},
	{Code: "iam.groups.update", Kind: API, Service: "iam-api", Method: "PATCH", Path: "/api/v1/iam/groups/:id", Description: "Change a group's name or description", Roles: iamAdmin},
	{Code: "iam.groups.members.put", Kind: API, Service: "iam-api", Method: "PUT", Path: "/api/v1/iam/groups/:id/members/:user_id", Description: "Add a member, or change their expiry", Roles: iamAdmin},
	{Code: "iam.groups.members.delete", Kind: API, Service: "iam-api", Method: "DELETE", Path: "/api/v1/iam/groups/:id/members/:user_id", Description: "Remove a member", Roles: iamAdmin},
	{Code: "iam.groups.roles.put", Kind: API, Service: "iam-api", Method: "PUT", Path: "/api/v1/iam/groups/:id/roles/:role_id", Description: "Give a group a role", Roles: iamAdmin},
	{Code: "iam.groups.roles.delete", Kind: API, Service: "iam-api", Method: "DELETE", Path: "/api/v1/iam/groups/:id/roles/:role_id", Description: "Take a role from a group", Roles: iamAdmin},
	{Code: "iam.roles.list", Kind: API, Service: "iam-api", Method: "GET", Path: "/api/v1/iam/roles", Description: "List roles", Roles: iamRead},
	{Code: "iam.roles.create", Kind: API, Service: "iam-api", Method: "POST", Path: "/api/v1/iam/roles", Description: "Create a role", Roles: iamAdmin},
	{Code: "iam.roles.get", Kind: API, Service: "iam-api", Method: "GET", Path: "/api/v1/iam/roles/:id", Description: "A role, its access and the groups with it", Roles: iamRead},
	{Code: "iam.roles.update", Kind: API, Service: "iam-api", Method: "PATCH", Path: "/api/v1/iam/roles/:id", Description: "Change a role's name or description", Roles: iamAdmin},
	{Code: "iam.roles.access.put", Kind: API, Service: "iam-api", Method: "PUT", Path: "/api/v1/iam/roles/:id/access/:access_id", Description: "Give a role an access entry", Roles: iamAdmin},
	{Code: "iam.roles.access.delete", Kind: API, Service: "iam-api", Method: "DELETE", Path: "/api/v1/iam/roles/:id/access/:access_id", Description: "Take an access entry from a role", Roles: iamAdmin},
	{Code: "iam.access.list", Kind: API, Service: "iam-api", Method: "GET", Path: "/api/v1/iam/access", Description: "The access catalog", Roles: iamRead},
	{Code: "iam.audit.list", Kind: API, Service: "iam-api", Method: "GET", Path: "/api/v1/iam/audit", Description: "The audit log, newest first", Roles: iamRead},

	// ledger-api user routes (internal/api/ledger_router.go). The
	// /internal/v1 routes use service tokens and aren't here (TRD §2, Q7).
	{Code: "ledger.my_account.read", Kind: API, Service: "ledger-api", Method: "GET", Path: "/api/v1/ledger/account", Description: "Your account and balances", Roles: customer},
	{Code: "ledger.my_transactions.list", Kind: API, Service: "ledger-api", Method: "GET", Path: "/api/v1/ledger/transactions", Description: "Your transactions", Roles: customer},
	{Code: "ledger.my_transactions.get", Kind: API, Service: "ledger-api", Method: "GET", Path: "/api/v1/ledger/transactions/:transaction_id", Description: "One of your transactions", Roles: customer},

	// ledger-console's API (internal/console/server.go)
	{Code: "console.ops.monitor.read", Kind: API, Service: "console", Method: "GET", Path: "/console/api/ops/monitor", Description: "The Monitor's data", Roles: ops},
	{Code: "console.ops.transactions.list", Kind: API, Service: "console", Method: "GET", Path: "/console/api/ops/transactions", Description: "Every account's transactions", Roles: ops},
	{Code: "console.ops.transactions.get", Kind: API, Service: "console", Method: "GET", Path: "/console/api/ops/transactions/:id", Description: "One transaction's audit trail", Roles: ops},
	{Code: "console.ops.accounts.list", Kind: API, Service: "console", Method: "GET", Path: "/console/api/ops/accounts", Description: "Every account", Roles: ops},
	{Code: "console.ops.accounts.get", Kind: API, Service: "console", Method: "GET", Path: "/console/api/ops/accounts/:id", Description: "One account", Roles: ops},
	{Code: "console.me.open", Kind: API, Service: "console", Method: "POST", Path: "/console/api/me/open", Description: "Open your account (demo)", Roles: customer},
	{Code: "console.me.credit", Kind: API, Service: "console", Method: "POST", Path: "/console/api/me/credit", Description: "Top up your account (demo)", Roles: customer},
	{Code: "console.me.debit", Kind: API, Service: "console", Method: "POST", Path: "/console/api/me/debit", Description: "Spend from your account (demo)", Roles: customer},
	// Relayed to iam-api and ledger-api, which check them (authRoutes, meRoutes).
	{Code: "console.proxy.auth_register", Kind: Proxied, Service: "console", Method: "POST", Path: "/console/api/auth/register"},
	{Code: "console.proxy.auth_login", Kind: Proxied, Service: "console", Method: "POST", Path: "/console/api/auth/login"},
	{Code: "console.proxy.auth_logout", Kind: Proxied, Service: "console", Method: "POST", Path: "/console/api/auth/logout"},
	{Code: "console.proxy.profile_get", Kind: Proxied, Service: "console", Method: "GET", Path: "/console/api/profile"},
	{Code: "console.proxy.profile_update", Kind: Proxied, Service: "console", Method: "PUT", Path: "/console/api/profile"},
	{Code: "console.proxy.password_change", Kind: Proxied, Service: "console", Method: "PUT", Path: "/console/api/password"},
	{Code: "console.proxy.me_account", Kind: Proxied, Service: "console", Method: "GET", Path: "/console/api/me/account"},
	{Code: "console.proxy.me_transactions", Kind: Proxied, Service: "console", Method: "GET", Path: "/console/api/me/transactions"},

	// Console pages (web/src/App.tsx)
	{Code: "page.monitor", Kind: Page, Service: Web, Path: "/", Description: "Monitor", Needs: []string{"console.ops.monitor.read"}, Roles: ops},
	{Code: "page.transactions", Kind: Page, Service: Web, Path: "/transactions", Description: "Transactions", Needs: []string{"console.ops.transactions.list"}, Roles: ops},
	{Code: "page.transaction", Kind: Page, Service: Web, Path: "/transactions/:id", Description: "Transaction", Needs: []string{"console.ops.transactions.get"}, Roles: ops},
	{Code: "page.accounts", Kind: Page, Service: Web, Path: "/accounts", Description: "Accounts", Needs: []string{"console.ops.accounts.list"}, Roles: ops},
	{Code: "page.account", Kind: Page, Service: Web, Path: "/accounts/:id", Description: "Account", Needs: []string{"console.ops.accounts.get"}, Roles: ops},
	{Code: "page.my_account", Kind: Page, Service: Web, Path: "/me", Description: "My account",
		Needs: []string{"ledger.my_account.read", "ledger.my_transactions.list", "console.me.open", "console.me.credit", "console.me.debit"}, Roles: customer},
	{Code: "page.profile", Kind: Page, Service: Web, Path: "/profile", Description: "Profile",
		Needs: []string{"iam.profile.read", "iam.profile.update", "iam.password.change"}, Roles: customer},
	// The IAM screens (IAM M4): auditors read, IAM admins also change.
	{Code: "page.iam.users", Kind: Page, Service: Web, Path: "/iam/users", Description: "Users", Needs: []string{"iam.users.list"}, Roles: iamRead},
	{Code: "page.iam.user", Kind: Page, Service: Web, Path: "/iam/users/:id", Description: "User", Needs: []string{"iam.users.get"}, Roles: iamRead},
	{Code: "page.iam.groups", Kind: Page, Service: Web, Path: "/iam/groups", Description: "Groups", Needs: []string{"iam.groups.list"}, Roles: iamRead},
	{Code: "page.iam.group", Kind: Page, Service: Web, Path: "/iam/groups/:id", Description: "Group", Needs: []string{"iam.groups.get"}, Roles: iamRead},
	{Code: "page.iam.roles", Kind: Page, Service: Web, Path: "/iam/roles", Description: "Roles", Needs: []string{"iam.roles.list"}, Roles: iamRead},
	{Code: "page.iam.role", Kind: Page, Service: Web, Path: "/iam/roles/:id", Description: "Role", Needs: []string{"iam.roles.get", "iam.access.list"}, Roles: iamRead},
	{Code: "page.iam.audit", Kind: Page, Service: Web, Path: "/iam/audit", Description: "Audit log", Needs: []string{"iam.audit.list"}, Roles: iamRead},
	{Code: "page.iam.access", Kind: Page, Service: Web, Path: "/iam/access", Description: "Access catalog", Needs: []string{"iam.access.list"}, Roles: iamRead},
	{Code: "page.login", Kind: Public, Service: Web, Path: "/login", Description: "Log in"},
	{Code: "page.register", Kind: Public, Service: Web, Path: "/register", Description: "Register"},
	{Code: "page.not_found", Kind: Public, Service: Web, Path: "*", Description: "Not found"},
}

// IAMPrefix is where iam-api serves the IAM API; ConsoleIAMPrefix is where
// the console relays it (IAM M4.2).
const (
	IAMPrefix        = "/api/v1/iam"
	ConsoleIAMPrefix = "/console/api/iam"
)

// withConsoleIAMProxies adds a Proxied console entry for each iam-api route
// under IAMPrefix: the console relays it, with the user's own token, to the
// same path under iam-api, whose guard checks it. Derived, so the two can't
// drift; the console's TestIAMProxyRoutesMatchCatalog checks its routes
// against them.
func withConsoleIAMProxies(entries []Entry) []Entry {
	out := slices.Clone(entries)
	for _, e := range entries {
		if e.Service != "iam-api" || e.Kind != API || !strings.HasPrefix(e.Path, IAMPrefix) {
			continue
		}
		out = append(out, Entry{
			Code:    "console.proxy." + ProxyOperation(e.Code),
			Kind:    Proxied,
			Service: "console",
			Method:  e.Method,
			Path:    ConsoleIAMPrefix + strings.TrimPrefix(e.Path, IAMPrefix),
		})
	}
	return out
}

// ProxyOperation names the console's relay of an IAM API code, as its
// catalog entry and its dependency.call operation: iam.users.list becomes
// iam_users_list.
func ProxyOperation(code string) string { return strings.ReplaceAll(code, ".", "_") }

// All returns a copy of every entry.
func All() []Entry { return slices.Clone(all) }

// Lookup returns the entry with code.
func Lookup(code string) (Entry, bool) {
	for _, e := range all {
		if e.Code == code {
			return e, true
		}
	}
	return Entry{}, false
}

// ForService returns the entries of one service.
func ForService(service string) []Entry {
	var out []Entry
	for _, e := range all {
		if e.Service == service {
			out = append(out, e)
		}
	}
	return out
}

var (
	codeFormat = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)
	methods    = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
)

// Validate checks a list of entries: unique codes and routes, well-formed
// codes, methods only on Go routes, pages that need existing API entries,
// and only seed roles (never super-admin, which gets everything anyway).
func Validate(entries []Entry) error {
	var errs []error
	byCode := map[string]Entry{}
	routes := map[string]string{}
	for _, e := range entries {
		bad := func(format string, args ...any) {
			errs = append(errs, fmt.Errorf("%s: "+format, append([]any{e.Code}, args...)...))
		}
		if !codeFormat.MatchString(e.Code) {
			bad("malformed code")
		}
		if _, dup := byCode[e.Code]; dup {
			bad("duplicate code")
		}
		byCode[e.Code] = e
		if e.Path == "" || e.Service == "" {
			bad("service and path are required")
		}
		switch e.Kind {
		case API, Proxied:
			if e.Service == Web {
				bad("web entries are pages")
			}
		case Page:
			if e.Service != Web {
				bad("pages belong to %s", Web)
			}
			if len(e.Needs) == 0 {
				bad("a page lists the API codes it calls")
			}
		case Public:
		default:
			bad("unknown kind %q", e.Kind)
		}
		if e.Service == Web {
			if e.Method != "" {
				bad("pages have no method")
			}
		} else if !slices.Contains(methods, e.Method) {
			bad("method %q", e.Method)
		}
		if !e.Stored() && len(e.Roles) > 0 {
			bad("%s entries aren't stored, so they can't be granted", e.Kind)
		}
		for _, r := range e.Roles {
			if r == "super-admin" {
				bad("super-admin gets every entry; don't list it")
			} else if !slices.Contains(knownRoles, r) {
				bad("unknown role %q", r)
			}
		}
		key := e.Service + " " + e.Method + " " + e.Path
		if other, dup := routes[key]; dup {
			bad("same route as %s", other)
		}
		routes[key] = e.Code
	}
	for _, e := range entries {
		for _, n := range e.Needs {
			if need, ok := byCode[n]; !ok || need.Kind != API {
				errs = append(errs, fmt.Errorf("%s: needs %s, which isn't an API entry", e.Code, n))
			}
		}
	}
	return errors.Join(errs...)
}
