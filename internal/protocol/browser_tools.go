package protocol

import "strings"

const (
	BrowserToolsDir     = "/opt/yass-browser-tools"
	BrowserToolsPackage = "@playwright/mcp@0.0.86"
	BrowserToolsPort    = 9224
)

type BrowserToolParam struct {
	Name        string
	Type        string
	Description string
	Required    bool
	Positional  bool
}

type BrowserTool struct {
	Name        string
	Description string
	Params      []BrowserToolParam
}

type BrowserToolResponse struct {
	Text      string `json:"text"`
	IsError   bool   `json:"is_error"`
	Truncated bool   `json:"truncated,omitempty"`
}

const browserTargetDesc = "Element ref from the latest browser_snapshot (for example e12), or a unique CSS selector"

var BrowserTools = []BrowserTool{
	{
		Name:        "browser_navigate",
		Description: "Open a URL in the sandbox's Chromium. Use the browser_* tools for web pages: they act on page elements by ref and are faster and more reliable than the X-display click and type tools.",
		Params: []BrowserToolParam{
			{Name: "url", Type: "string", Description: "URL to open, for example http://localhost:3000", Required: true, Positional: true},
		},
	},
	{
		Name:        "browser_navigate_back",
		Description: "Go back to the previous page in the current tab.",
	},
	{
		Name:        "browser_snapshot",
		Description: "Return the current page as an accessibility tree. Every element carries a ref (for example [ref=e12]) that browser_click, browser_type and the other element tools accept as target. Take a new snapshot after the page changes.",
		Params: []BrowserToolParam{
			{Name: "target", Type: "string", Description: "Limit the snapshot to this element ref or CSS selector"},
			{Name: "depth", Type: "number", Description: "Limit the depth of the tree"},
		},
	},
	{
		Name:        "browser_click",
		Description: "Click an element on the page.",
		Params: []BrowserToolParam{
			{Name: "target", Type: "string", Description: browserTargetDesc, Required: true, Positional: true},
			{Name: "doubleClick", Type: "boolean", Description: "Double click instead of a single click"},
			{Name: "button", Type: "string", Description: "left (default), right or middle"},
		},
	},
	{
		Name:        "browser_type",
		Description: "Fill text into an input, textarea or other editable element, replacing what is there.",
		Params: []BrowserToolParam{
			{Name: "target", Type: "string", Description: browserTargetDesc, Required: true, Positional: true},
			{Name: "text", Type: "string", Description: "Text to enter", Required: true, Positional: true},
			{Name: "submit", Type: "boolean", Description: "Press Enter after the text"},
			{Name: "slowly", Type: "boolean", Description: "Type one character at a time, for pages that react to each key"},
		},
	},
	{
		Name:        "browser_fill_form",
		Description: "Fill several form fields in one call.",
		Params: []BrowserToolParam{
			{Name: "fields", Type: "array", Description: "List of objects with target (element ref or selector), name (field label), type (textbox, checkbox, radio, combobox or slider) and value", Required: true},
		},
	},
	{
		Name:        "browser_select_option",
		Description: "Choose one or more options in a dropdown.",
		Params: []BrowserToolParam{
			{Name: "target", Type: "string", Description: browserTargetDesc, Required: true, Positional: true},
			{Name: "values", Type: "array", Description: "Option values or labels to select", Required: true, Positional: true},
		},
	},
	{
		Name:        "browser_press_key",
		Description: "Press a key on the page, for example Enter, Escape, ArrowDown or a single character.",
		Params: []BrowserToolParam{
			{Name: "key", Type: "string", Description: "Key name or character", Required: true, Positional: true},
		},
	},
	{
		Name:        "browser_hover",
		Description: "Move the mouse over an element.",
		Params: []BrowserToolParam{
			{Name: "target", Type: "string", Description: browserTargetDesc, Required: true, Positional: true},
		},
	},
	{
		Name:        "browser_wait_for",
		Description: "Wait for text to appear, for text to disappear, or for a number of seconds.",
		Params: []BrowserToolParam{
			{Name: "text", Type: "string", Description: "Wait until this text is on the page"},
			{Name: "textGone", Type: "string", Description: "Wait until this text is no longer on the page"},
			{Name: "time", Type: "number", Description: "Seconds to wait, at most 30"},
		},
	},
	{
		Name:        "browser_console_messages",
		Description: "Return the page's console messages since the last navigation.",
		Params: []BrowserToolParam{
			{Name: "level", Type: "string", Description: "error, warning, info (default) or debug; each level includes the more severe ones"},
			{Name: "all", Type: "boolean", Description: "Return messages since the session began, not only since the last navigation"},
		},
	},
	{
		Name:        "browser_network_requests",
		Description: "List the network requests the page made since it loaded.",
		Params: []BrowserToolParam{
			{Name: "filter", Type: "string", Description: "Only requests whose URL matches this regular expression"},
			{Name: "static", Type: "boolean", Description: "Include images, fonts, scripts and other static files"},
		},
	},
	{
		Name:        "browser_tabs",
		Description: "List, open, close or select browser tabs.",
		Params: []BrowserToolParam{
			{Name: "action", Type: "string", Description: "list, new, close or select", Required: true, Positional: true},
			{Name: "url", Type: "string", Description: "URL to open, for action new"},
			{Name: "index", Type: "number", Description: "Tab index for close or select; close without it closes the current tab"},
		},
	},
	{
		Name:        "browser_evaluate",
		Description: "Run a JavaScript function in the page and return its result.",
		Params: []BrowserToolParam{
			{Name: "function", Type: "string", Description: "A function such as () => document.title, or (element) => element.value when target is set", Required: true, Positional: true},
			{Name: "target", Type: "string", Description: "Element ref or selector passed to the function"},
		},
	},
}

func FindBrowserTool(name string) (BrowserTool, bool) {
	name = strings.TrimSpace(name)
	if !strings.HasPrefix(name, "browser_") {
		name = "browser_" + name
	}
	for _, t := range BrowserTools {
		if t.Name == name {
			return t, true
		}
	}
	return BrowserTool{}, false
}

func (t BrowserTool) ShortName() string {
	return strings.TrimPrefix(t.Name, "browser_")
}

func (t BrowserTool) FilterArguments(args map[string]any) (map[string]any, string) {
	out := make(map[string]any, len(args))
	for _, p := range t.Params {
		v, ok := args[p.Name]
		if !ok || v == nil {
			if p.Required {
				return nil, p.Name
			}
			continue
		}
		out[p.Name] = v
	}
	return out, ""
}
