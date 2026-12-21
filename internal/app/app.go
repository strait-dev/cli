// Package app is the user's project: the package manager, the host and the
// scripts of its package.json, and a way to run a script in its own process
// group so Ctrl-C and a cancelled context stop everything it started.
package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// PackageManager is the tool that runs the scripts.
type PackageManager string

// Package managers, named as their binaries.
const (
	NPM  PackageManager = "npm"
	PNPM PackageManager = "pnpm"
	Yarn PackageManager = "yarn"
	Bun  PackageManager = "bun"
)

// Host is where the project's code runs in production. HostUnknown means the
// project shows no sign of one.
type Host string

// Hosts.
const (
	HostUnknown    Host = ""
	HostVercel     Host = "vercel"
	HostCloudflare Host = "cloudflare"
	HostExpress    Host = "express"
	HostLambda     Host = "lambda"
	HostNetlify    Host = "netlify"
)

// DefaultStopGrace is how long a stopped script has to exit after SIGTERM before the group is killed.
const DefaultStopGrace = 5 * time.Second

var (
	// ErrNoPackageJSON means the folder has no package.json.
	ErrNoPackageJSON = errors.New("no package.json in the folder")
	// ErrScriptNotFound means package.json has no such script.
	ErrScriptNotFound = errors.New("the script is not in package.json")
)

// App is a project folder.
type App struct {
	// Dir is the project folder. Scripts run in it.
	Dir string
	// Name is the "name" of package.json.
	Name string
	// PackageManager runs the scripts.
	PackageManager PackageManager
	// Host is the production host, or HostUnknown.
	Host Host
	// Scripts maps a script name to its command, from package.json.
	Scripts map[string]string
	// StopGrace is how long Run waits after SIGTERM before it kills the group.
	// Zero means DefaultStopGrace.
	StopGrace time.Duration
	// DropEnv names environment variables of this process that the script must not inherit.
	// They are removed before Run adds its own env, so a name in both ends up set.
	DropEnv []string
	// Args are passed to the script after its name. npm needs a "--" before them; the
	// other package managers take them as they are.
	Args []string
	// Environ returns the environment the script inherits, before DropEnv. Nil means the
	// environment of this process.
	Environ func() []string
}

// packageJSON reads the keys of npm's package.json, which are camelCase: tagliatelle wants snake case.
type packageJSON struct {
	Name                 string            `json:"name"`
	PackageManager       string            `json:"packageManager"` //nolint:tagliatelle // npm's key
	Scripts              map[string]string `json:"scripts"`
	Dependencies         map[string]string `json:"dependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`      //nolint:tagliatelle // npm's key
	OptionalDependencies map[string]string `json:"optionalDependencies"` //nolint:tagliatelle // npm's key
}

// Detect reads the project in dir. It returns ErrNoPackageJSON when dir has none.
func Detect(dir string) (App, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return App{}, fmt.Errorf("%w: %s", ErrNoPackageJSON, dir)
	}
	if err != nil {
		return App{}, fmt.Errorf("read package.json: %w", err)
	}
	var pkg packageJSON
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return App{}, fmt.Errorf("parse package.json in %s: %w", dir, err)
	}
	return App{
		Dir:            dir,
		Name:           pkg.Name,
		PackageManager: detectPackageManager(dir, pkg),
		Host:           detectHost(dir, pkg),
		Scripts:        pkg.Scripts,
	}, nil
}

// lockfiles are in priority order: when a folder has two, the first wins.
var lockfiles = []struct {
	file string
	pm   PackageManager
}{
	{"bun.lock", Bun},
	{"bun.lockb", Bun},
	{"pnpm-lock.yaml", PNPM},
	{"yarn.lock", Yarn},
	{"package-lock.json", NPM},
	{"npm-shrinkwrap.json", NPM},
}

func detectPackageManager(dir string, pkg packageJSON) PackageManager {
	for _, l := range lockfiles {
		if exists(filepath.Join(dir, l.file)) {
			return l.pm
		}
	}
	name, _, _ := strings.Cut(pkg.PackageManager, "@")
	switch pm := PackageManager(name); pm {
	case NPM, PNPM, Yarn, Bun:
		return pm
	}
	return NPM
}

// hostSigns lists, per host, the config files and the dependencies that show it. Hosts are
// tried in this order, and Express is last: it runs under any of the others.
var hostSigns = []struct {
	host  Host
	files []string
	deps  []string
}{
	{HostVercel, []string{"vercel.json", ".vercel"}, []string{"vercel", "@vercel/"}},
	{HostCloudflare, []string{"wrangler.toml", "wrangler.json", "wrangler.jsonc"}, []string{"wrangler", "@cloudflare/"}},
	{HostNetlify, []string{"netlify.toml"}, []string{"netlify-cli", "@netlify/"}},
	{
		HostLambda,
		[]string{"serverless.yml", "serverless.yaml", "serverless.ts", "samconfig.toml", "sst.config.ts"},
		[]string{"aws-lambda", "@types/aws-lambda", "serverless", "sst", "@middy/core", "aws-lambda-ric"},
	},
	{HostExpress, nil, []string{"express"}},
}

func detectHost(dir string, pkg packageJSON) Host {
	for _, h := range hostSigns {
		if slices.ContainsFunc(h.files, func(f string) bool { return exists(filepath.Join(dir, f)) }) {
			return h.host
		}
	}
	names := make([]string, 0, len(pkg.Dependencies)+len(pkg.DevDependencies)+len(pkg.OptionalDependencies))
	for _, m := range []map[string]string{pkg.Dependencies, pkg.DevDependencies, pkg.OptionalDependencies} {
		names = slices.AppendSeq(names, maps.Keys(m))
	}
	for _, h := range hostSigns {
		if slices.ContainsFunc(h.deps, func(dep string) bool { return dependsOn(names, dep) }) {
			return h.host
		}
	}
	return HostUnknown
}

// dependsOn reports whether names has dep. A dep that ends in a slash is a scope, such as "@vercel/", and
// matches every package under it.
func dependsOn(names []string, dep string) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		return name == dep || (strings.HasSuffix(dep, "/") && strings.HasPrefix(name, dep))
	})
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// HasScript reports whether package.json defines the script.
func (a App) HasScript(name string) bool {
	_, ok := a.Scripts[name]
	return ok
}

// ScriptNames returns the names of the scripts, sorted.
func (a App) ScriptNames() []string {
	names := make([]string, 0, len(a.Scripts))
	for n := range a.Scripts {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func (a App) stopGrace() time.Duration {
	if a.StopGrace > 0 {
		return a.StopGrace
	}
	return DefaultStopGrace
}
