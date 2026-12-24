package ui

import "strings"

// Masthead is what the top bar says about a page: its name, and one sentence
// that starts with the verb somebody came to do.
//
// The two used to be written on every page as an eyebrow, a heading and a lede,
// at five different sizes. They are here instead because the bar is drawn by the
// layout — one place, one size, always on screen while the page scrolls — and the
// layout knows the route and nothing else about the page.
type Masthead struct {
	Title, Sub string
}

// mastheads is by route pattern. Sentences stay under sixty characters: they are
// one line beside a page's buttons, and one that is cut off with an ellipsis has
// said nothing.
var mastheads = map[string]Masthead{
	"/":                   {"Overview", "See what every service is doing right now."},
	"/checks":             {"Checks", "Watch a service's URL, whatever machines sit behind it."},
	"/views":              {"Views", "Keep the questions you ask your telemetry as panels."},
	"/logs":               {"Logs", "Search the live tail, newest first."},
	"/traces":             {"Traces", "Follow one request through every service it touched."},
	"/metrics":            {"Metrics", "Chart the instruments your services report."},
	"/analytics":          {"Analytics", "See which pages people opened and what they pressed."},
	"/cluster":            {"Cluster", "Watch your machines and run their stored commands."},
	"/deploys":            {"Deploys", "Put a version on your machines, one at a time."},
	"/registries":         {"Registries", "Browse the images your stored keys unlock."},
	"/storage":            {"Storage", "Browse buckets and hand out their keys."},
	"/secrets":            {"Secrets", "Keep what each application boots with."},
	"/settings":           {"Data storage", "Decide how much telemetry guard keeps."},
	"/settings/cloud":     {"Cloud accounts", "Store one key per provider account."},
	"/settings/alerts":    {"Alerts", "Say what is worth hearing about, and where it goes."},
	"/settings/assistant": {"Assistant", "Ask in your own words, and let your agents ask too."},
	"/settings/members":   {"Members", "Invite people, and decide who may change things."},
	"/settings/security":  {"Security", "Choose who proves that people are who they say."},
	"/settings/config":    {"Configuration", "Change the variables guard reads when it starts."},
	"/settings/backup":    {"Backup", "Export guard's configuration, or restore it."},
	"/settings/info":      {"Info", "Check what this instance is running, and on what."},
}

// MastheadFor is the bar for a path. A machine's own page is named by its data
// once that arrives, so what is here is what stands in for it until then; a route
// nobody wrote a sentence for is named and says nothing more.
func MastheadFor(path string) Masthead {
	if masthead, ok := mastheads[path]; ok {
		return masthead
	}
	if IsMachine(path) {
		return Masthead{"Machine", "Read one machine, and run something on it."}
	}
	name := strings.Trim(path, "/")
	if at := strings.LastIndex(name, "/"); at >= 0 {
		name = name[at+1:]
	}
	if name == "" {
		return Masthead{Title: "Guard"}
	}
	return Masthead{Title: strings.ToUpper(name[:1]) + name[1:]}
}

// IsMachine reports whether a path is one machine's page.
func IsMachine(path string) bool { return strings.HasPrefix(path, "/cluster/") }
