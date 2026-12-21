// Package scaffold writes a Strait TypeScript project into a folder.
//
// A project is one of a small set of host templates (Next.js on Vercel,
// Cloudflare Workers, Express, AWS Lambda, Netlify) on the @strait/ts SDK, plus
// the files a coding agent reads: an AGENTS.md section and a skill file.
// Writing is additive: a file that already exists is never touched, so running
// the scaffold twice changes nothing.
package scaffold

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"text/template"
)

//go:embed all:templates
var templateFS embed.FS

const (
	templatesRoot  = "templates"
	sharedDir      = "shared"
	agentsFileName = "AGENTS.md"
	skillPath      = ".claude/skills/strait/SKILL.md"

	// sectionBegin and sectionEnd fence the Strait section of AGENTS.md. The
	// begin marker is how a second run knows the section is already there.
	sectionBegin = "<!-- strait:begin -->"
	sectionEnd   = "<!-- strait:end -->"

	templateSuffix = ".tmpl"
	dirMode        = 0o750
	fileMode       = 0o644
)

// ErrUnknownHost is wrapped by the error Write returns for a host it has no
// template for. The message lists the valid hosts.
var ErrUnknownHost = errors.New("unknown host")

// ErrInvalidProjectName is wrapped by the error Write returns when the project
// name cannot become an npm package name.
var ErrInvalidProjectName = errors.New("invalid project name")

// Options selects what Write creates.
type Options struct {
	// Host is one of Hosts().
	Host string
	// ProjectName becomes the package name. When empty, the base name of the
	// destination folder is used.
	ProjectName string
}

// Report says what Write did. Every path is relative to the destination and
// uses forward slashes. The slices are never nil, so the JSON has arrays.
type Report struct {
	Host        string   `json:"host"`
	ProjectName string   `json:"project_name"`
	Created     []string `json:"created"`
	// Updated holds files that existed and received the AGENTS.md section.
	Updated []string `json:"updated"`
	// Skipped holds files that already existed and were left as they are.
	Skipped []string `json:"skipped"`
}

// Hosts returns the valid host names, sorted.
func Hosts() []string {
	entries, err := fs.ReadDir(templateFS, templatesRoot)
	if err != nil {
		// The embedded tree is fixed at build time, so this cannot happen.
		return nil
	}
	hosts := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() && e.Name() != sharedDir {
			hosts = append(hosts, e.Name())
		}
	}
	sort.Strings(hosts)
	return hosts
}

// Write adds the files of the host template to dest, creating dest when it is
// missing. It never overwrites or deletes a file. An existing AGENTS.md gets
// the Strait section appended once; every other existing file is skipped.
func Write(dest string, opts Options) (Report, error) {
	hosts := Hosts()
	if !slices.Contains(hosts, opts.Host) {
		return Report{}, fmt.Errorf("scaffold: %w %q: valid hosts are %s",
			ErrUnknownHost, opts.Host, strings.Join(hosts, ", "))
	}

	name, err := projectName(dest, opts.ProjectName)
	if err != nil {
		return Report{}, err
	}
	if err := os.MkdirAll(dest, dirMode); err != nil {
		return Report{}, fmt.Errorf("scaffold: create %s: %w", dest, err)
	}

	files, err := render(opts.Host, name)
	if err != nil {
		return Report{}, err
	}

	root, err := os.OpenRoot(dest)
	if err != nil {
		return Report{}, fmt.Errorf("scaffold: open %s: %w", dest, err)
	}
	defer root.Close()

	report := Report{
		Host:        opts.Host,
		ProjectName: name,
		Created:     []string{},
		Updated:     []string{},
		Skipped:     []string{},
	}
	for _, f := range files {
		outcome, err := put(root, f)
		if err != nil {
			return report, err
		}
		switch outcome {
		case created:
			report.Created = append(report.Created, f.path)
		case updated:
			report.Updated = append(report.Updated, f.path)
		case skipped:
			report.Skipped = append(report.Skipped, f.path)
		}
	}
	return report, nil
}

type outcome int

const (
	created outcome = iota
	updated
	skipped
)

// file is one rendered output file. section marks the AGENTS.md section, which
// merges into an existing file instead of being skipped.
type file struct {
	path    string
	content []byte
	section bool
}

// put writes one file without overwriting anything.
func put(root *os.Root, f file) (outcome, error) {
	if dir := path.Dir(f.path); dir != "." {
		if err := root.MkdirAll(dir, dirMode); err != nil {
			return skipped, fmt.Errorf("scaffold: create folder %s: %w", dir, err)
		}
	}

	// O_EXCL makes "create" and "already exists" one atomic decision.
	w, err := root.OpenFile(f.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	switch {
	case err == nil:
		_, werr := w.Write(f.content)
		cerr := w.Close()
		if err := errors.Join(werr, cerr); err != nil {
			return skipped, fmt.Errorf("scaffold: write %s: %w", f.path, err)
		}
		return created, nil
	case errors.Is(err, fs.ErrExist):
		if f.section {
			return appendSection(root, f)
		}
		return skipped, nil
	default:
		return skipped, fmt.Errorf("scaffold: create %s: %w", f.path, err)
	}
}

// appendSection adds the fenced section to an existing AGENTS.md unless the
// begin marker is already there.
func appendSection(root *os.Root, f file) (outcome, error) {
	existing, err := root.ReadFile(f.path)
	if err != nil {
		return skipped, fmt.Errorf("scaffold: read %s: %w", f.path, err)
	}
	if bytes.Contains(existing, []byte(sectionBegin)) {
		return skipped, nil
	}

	var add []byte
	if len(existing) > 0 {
		if !bytes.HasSuffix(existing, []byte("\n")) {
			add = append(add, '\n')
		}
		add = append(add, '\n')
	}
	add = append(add, f.content...)

	w, err := root.OpenFile(f.path, os.O_WRONLY|os.O_APPEND, fileMode)
	if err != nil {
		return skipped, fmt.Errorf("scaffold: open %s: %w", f.path, err)
	}
	_, werr := w.Write(add)
	cerr := w.Close()
	if err := errors.Join(werr, cerr); err != nil {
		return skipped, fmt.Errorf("scaffold: append to %s: %w", f.path, err)
	}
	return updated, nil
}

// render builds every output file for a host, sorted by path. Only files with
// the .tmpl suffix go through text/template, and they get only the project name.
func render(host, name string) ([]file, error) {
	data := struct{ ProjectName string }{ProjectName: name}

	var files []file
	hostRoot := path.Join(templatesRoot, host)
	err := fs.WalkDir(templateFS, hostRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(p, hostRoot+"/")
		content, err := renderFile(p, data)
		if err != nil {
			return err
		}
		files = append(files, file{path: outputName(rel), content: content})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scaffold: read templates for %s: %w", host, err)
	}

	for _, shared := range []struct {
		src, dst string
		section  bool
	}{
		{"agents-section.md.tmpl", agentsFileName, true},
		{"skill.md.tmpl", skillPath, false},
	} {
		content, err := renderFile(path.Join(templatesRoot, sharedDir, shared.src), data)
		if err != nil {
			return nil, err
		}
		files = append(files, file{path: shared.dst, content: content, section: shared.section})
	}

	sort.Slice(files, func(i, j int) bool { return files[i].path < files[j].path })
	return files, nil
}

func renderFile(p string, data any) ([]byte, error) {
	raw, err := templateFS.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("scaffold: read template %s: %w", p, err)
	}
	if !strings.HasSuffix(p, templateSuffix) {
		return raw, nil
	}
	tmpl, err := template.New(p).Option("missingkey=error").Parse(string(raw))
	if err != nil {
		return nil, fmt.Errorf("scaffold: parse template %s: %w", p, err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return nil, fmt.Errorf("scaffold: render template %s: %w", p, err)
	}
	return buf.Bytes(), nil
}

// outputName maps an embedded name to its path in the project: the .tmpl suffix
// goes, and "gitignore" becomes ".gitignore" so the embedded tree has no
// dotfile that git or the module cache could treat specially.
func outputName(rel string) string {
	rel = strings.TrimSuffix(rel, templateSuffix)
	if path.Base(rel) == "gitignore" {
		return path.Join(path.Dir(rel), ".gitignore")
	}
	return rel
}

var (
	npmNameInvalid = regexp.MustCompile(`[^a-z0-9._~-]+`)
	npmNameTrim    = regexp.MustCompile(`^[._-]+|[._-]+$`)
)

const maxNameLength = 214

// projectName turns the option, or the folder name, into a valid npm package
// name: lowercase, with runs of other characters collapsed to one dash.
func projectName(dest, requested string) (string, error) {
	raw := strings.TrimSpace(requested)
	if raw == "" {
		abs, err := absBase(dest)
		if err != nil {
			return "", err
		}
		raw = abs
	}
	name := npmNameInvalid.ReplaceAllString(strings.ToLower(raw), "-")
	name = npmNameTrim.ReplaceAllString(name, "")
	if name == "" || len(name) > maxNameLength {
		return "", fmt.Errorf("scaffold: %w %q: use 1 to %d letters, digits, dots or dashes",
			ErrInvalidProjectName, raw, maxNameLength)
	}
	return name, nil
}

func absBase(dest string) (string, error) {
	abs, err := filepath.Abs(dest)
	if err != nil {
		return "", fmt.Errorf("scaffold: resolve %s: %w", dest, err)
	}
	return filepath.Base(abs), nil
}
