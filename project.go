package main

// Projects: the projects table in ~/.dotfiles/modules/llms/skills/projects/
// SKILL.md maps a directory path to a project name. History's by-project view
// groups sessions by it; anything outside the table falls back to the
// directory's basename ("Other" for home, /, /tmp and empty cwds).

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type projectPath struct {
	name string
	path string
}

var (
	projectsMu    sync.Mutex
	projectsFile  string
	projectsMtime time.Time
	projectsList  []projectPath
)

func projectsTablePath() string {
	if p := os.Getenv("ACP_MOBILE_PROJECTS_MD"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".dotfiles", "modules", "llms", "skills", "projects", "SKILL.md")
}

// projectsTable reads the project | path rows of the projects skill, cached
// until the file's mtime changes.
func projectsTable() []projectPath {
	path := projectsTablePath()
	fi, err := os.Stat(path)
	if err != nil {
		return nil
	}
	projectsMu.Lock()
	defer projectsMu.Unlock()
	if projectsFile == path && projectsMtime.Equal(fi.ModTime()) {
		return projectsList
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	home, _ := os.UserHomeDir()
	var out []projectPath
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) < 2 {
			continue
		}
		name := strings.TrimSpace(cells[0])
		if name == "" || name == "Project" || strings.Trim(name, "-: ") == "" {
			continue
		}
		// The path cell has the path in backticks, sometimes with a
		// trailing comment ("`~/.dotfiles/hosts.org`").
		c := strings.TrimSpace(cells[1])
		open := strings.Index(c, "`")
		if open < 0 {
			continue
		}
		rest := c[open+1:]
		close := strings.Index(rest, "`")
		if close < 0 {
			continue
		}
		p := strings.TrimSpace(rest[:close])
		if strings.HasPrefix(p, "~/") && home != "" {
			p = filepath.Join(home, p[2:])
		}
		if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "*?<>") {
			continue
		}
		out = append(out, projectPath{name: name, path: filepath.Clean(p)})
	}
	projectsFile, projectsMtime, projectsList = path, fi.ModTime(), out
	return out
}

// projectFromCwd names the project a session's working directory belongs to:
// the longest matching path in the projects table, else the directory's
// basename, else "Other".
func projectFromCwd(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return "Other"
	}
	cwd = filepath.Clean(cwd)
	home, _ := os.UserHomeDir()
	if cwd == "/" || cwd == home || cwd == "/tmp" || cwd == filepath.Clean(os.TempDir()) {
		return "Other"
	}
	best, bestLen := "", -1
	for _, p := range projectsTable() {
		if cwd == p.path || strings.HasPrefix(cwd, p.path+string(os.PathSeparator)) {
			if len(p.path) > bestLen {
				best, bestLen = p.name, len(p.path)
			}
		}
	}
	if best != "" {
		return best
	}
	if b := filepath.Base(cwd); b != "" && b != "." && b != string(os.PathSeparator) {
		return b
	}
	return "Other"
}
