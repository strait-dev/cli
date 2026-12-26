// Command llmsfull writes docs/llms-full.txt: every page of the docs site in the order of docs/docs.json,
// then the embedded agent guide (cmd/strait/guide.md). Run it from the repository root with `make llms`.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	navFile   = "docs/docs.json"
	guideFile = "cmd/strait/guide.md"
	outFile   = "docs/llms-full.txt"
	header    = "# Strait CLI (full documentation)\n\n" +
		"> The command line of Strait, the open source durable execution engine. CLI 0.2.0 and later need Strait 2.0 or later; Strait 1.x needs CLI 0.1.x.\n\n" +
		"Agents: the embedded guide at the end (`strait guide`) holds the loop, the error shape and the exit codes.\n"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "llmsfull:", err)
		os.Exit(1)
	}
}

func run() error {
	raw, err := os.ReadFile(navFile)
	if err != nil {
		return fmt.Errorf("read the nav: %w", err)
	}
	var nav any
	if err := json.Unmarshal(raw, &nav); err != nil {
		return fmt.Errorf("parse %s: %w", navFile, err)
	}
	var b strings.Builder
	b.WriteString(header)
	for _, page := range pages(nav) {
		src, err := os.ReadFile(filepath.Join("docs", page+".mdx"))
		if err != nil {
			return fmt.Errorf("read page %s: %w", page, err)
		}
		title, body := splitFrontMatter(string(src))
		fmt.Fprintf(&b, "\n## %s\n\nPage: %s\n\n%s\n", title, page, plain(demote(strings.TrimSpace(body))))
	}
	guide, err := os.ReadFile(guideFile)
	if err != nil {
		return fmt.Errorf("read the guide: %w", err)
	}
	fmt.Fprintf(&b, "\n---\n\n# The embedded guide (`strait guide`)\n\n%s\n", demote(strings.TrimSpace(string(guide))))
	if err := os.WriteFile(outFile, []byte(b.String()), 0o644); err != nil { //nolint:gosec // a docs file, world-readable on purpose
		return fmt.Errorf("write %s: %w", outFile, err)
	}
	return nil
}

// pages walks the nav in order and returns every page path: a "pages" entry is a page path or a nested group.
func pages(node any) []string {
	var out []string
	switch v := node.(type) {
	case map[string]any:
		for _, key := range []string{"navigation", "tabs", "groups", "pages"} {
			if child, ok := v[key]; ok {
				out = append(out, pages(child)...)
			}
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
				continue
			}
			out = append(out, pages(item)...)
		}
	}
	return out
}

// splitFrontMatter returns the title of the front matter and the body after it.
func splitFrontMatter(src string) (title, body string) {
	rest, ok := strings.CutPrefix(src, "---\n")
	if !ok {
		return "", src
	}
	front, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		return "", src
	}
	for line := range strings.SplitSeq(front, "\n") {
		if v, ok := strings.CutPrefix(line, "title:"); ok {
			title = strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return title, body
}

// demote moves every Markdown heading one level down, outside code fences, so a page nests under its "##".
func demote(text string) string {
	lines := strings.Split(text, "\n")
	inFence := false
	for i, line := range lines {
		if strings.HasPrefix(line, "```") {
			inFence = !inFence
			continue
		}
		if !inFence && strings.HasPrefix(line, "#") {
			lines[i] = "#" + line
		}
	}
	return strings.Join(lines, "\n")
}

var (
	// titledTag opens a component whose title becomes a heading: a step, a card or an accordion.
	titledTag = regexp.MustCompile(`^<(Step|Card|Accordion)\b[^>]*\btitle="([^"]*)"[^>]*>$`)
	// anyTag is any other opening or closing tag of a Mintlify component, which is dropped.
	anyTag = regexp.MustCompile(`^</?[A-Z][A-Za-z]*\b[^>]*>$`)
)

// plain turns the Mintlify components of a page into Markdown: a titled component becomes a "###" heading,
// other component tags are dropped, and the content inside a component loses up to two spaces of indentation
// per enclosing component.
func plain(text string) string {
	var out []string
	depth := 0
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if m := titledTag.FindStringSubmatch(trimmed); m != nil {
			out = append(out, "### "+m[2])
			depth++
			continue
		}
		if anyTag.MatchString(trimmed) {
			if strings.HasPrefix(trimmed, "</") {
				depth = max(depth-1, 0)
			} else {
				depth++
			}
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		out = append(out, line[min(indent, 2*depth):])
	}
	return strings.Join(out, "\n")
}
