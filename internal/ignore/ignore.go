package ignore

import (
	"bufio"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

var defaultIgnoredDirs = map[string]bool{
	".git":          true,
	".hg":           true,
	".svn":          true,
	"node_modules":  true,
	"DerivedData":   true,
	".build":        true,
	".swiftpm":      true,
	"Pods":          true,
	"Carthage":      true,
	"target":        true,
	"dist":          true,
	"build":         true,
	".next":         true,
	".nuxt":         true,
	".turbo":        true,
	".vercel":       true,
	".cache":        true,
	"__pycache__":   true,
	".pytest_cache": true,
	".mypy_cache":   true,
	".ruff_cache":   true,
	".venv":         true,
	"venv":          true,
	"env":           true,
	"coverage":      true,
	".nyc_output":   true,
	".gradle":       true,
	".idea":         true,
	".vscode":       true,
	"vendor":        true,
	"xcuserdata":    true,
	".xcresult":     true,
	"CloudStorage":  true,
	".Trash":        true,
}

var homeTopNoiseDirs = map[string]bool{
	"Library":      true,
	"Applications": true,
	"Movies":       true,
	"Music":        true,
	"Pictures":     true,
	"Public":       true,
}

var defaultNoiseFiles = map[string]bool{
	"package-lock.json": true,
	"yarn.lock":         true,
	"pnpm-lock.yaml":    true,
	"bun.lockb":         true,
	"bun.lock":          true,
	"Cargo.lock":        true,
	"Podfile.lock":      true,
	"Package.resolved":  true,
	"poetry.lock":       true,
	"uv.lock":           true,
	"composer.lock":     true,
	"Gemfile.lock":      true,
	"flake.lock":        true,
	"go.sum":            true,
	".DS_Store":         true,
}

var defaultNoiseExts = map[string]bool{
	".svg":     true,
	".map":     true,
	".jsonl":   true,
	".png":     true,
	".jpg":     true,
	".jpeg":    true,
	".gif":     true,
	".webp":    true,
	".ico":     true,
	".icns":    true,
	".pdf":     true,
	".zip":     true,
	".tar":     true,
	".gz":      true,
	".bz2":     true,
	".xz":      true,
	".7z":      true,
	".dmg":     true,
	".pkg":     true,
	".woff":    true,
	".woff2":   true,
	".ttf":     true,
	".otf":     true,
	".eot":     true,
	".mp3":     true,
	".mp4":     true,
	".mov":     true,
	".wav":     true,
	".sqlite":  true,
	".sqlite3": true,
	".db":      true,
	".db-wal":  true,
	".db-shm":  true,
	".o":       true,
	".a":       true,
	".so":      true,
	".dylib":   true,
	".dll":     true,
	".exe":     true,
	".pyc":     true,
	".pyo":     true,
	".class":   true,
	".jar":     true,
	".wasm":    true,
	".pbxproj": true,
	".xcworkspacedata": true,
	".nib":     true,
	".storyboardc": true,
	".car":     true,
	".parquet": true,
	".arrow":   true,
	".safetensors": true,
	".bin":     true,
	".pt":      true,
	".pth":     true,
	".onnx":    true,
}

type rule struct {
	pattern  string
	negated  bool
	dirOnly  bool
	anchored bool
	baseOnly bool
	prefix   string // relative directory prefix for nested .gitignore files
}

type Matcher struct {
	IncludeNoise  bool
	IncludeHidden bool
	isHomeRoot    bool
	rules         []rule
}

func New(root string, includeNoise, includeHidden bool) *Matcher {
	isHome := false
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if abs, aerr := filepath.Abs(root); aerr == nil && filepath.Clean(abs) == filepath.Clean(home) {
			isHome = true
		}
	}
	m := &Matcher{
		IncludeNoise:  includeNoise,
		IncludeHidden: includeHidden,
		isHomeRoot:    isHome,
	}
	if !includeNoise {
		m.loadGitignore(filepath.Join(root, ".gitignore"), "")
		m.loadGitignore(filepath.Join(root, ".tokgrepignore"), "")
	}
	return m
}

// ExtendWithDir returns a child Matcher if dirAbs contains a nested .gitignore or .tokgrepignore.
func (m *Matcher) ExtendWithDir(dirAbs, dirRel string, hasGitignore, hasTokgrepignore bool) *Matcher {
	if m.IncludeNoise || (!hasGitignore && !hasTokgrepignore) {
		return m
	}
	cp := make([]rule, len(m.rules))
	copy(cp, m.rules)
	child := &Matcher{
		IncludeNoise:  m.IncludeNoise,
		IncludeHidden: m.IncludeHidden,
		isHomeRoot:    m.isHomeRoot,
		rules:         cp,
	}
	prefix := filepath.ToSlash(dirRel)
	if hasGitignore {
		child.loadGitignore(filepath.Join(dirAbs, ".gitignore"), prefix)
	}
	if hasTokgrepignore {
		child.loadGitignore(filepath.Join(dirAbs, ".tokgrepignore"), prefix)
	}
	return child
}

func (m *Matcher) loadGitignore(path, prefix string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := rule{prefix: prefix}
		if strings.HasPrefix(line, "!") {
			r.negated = true
			line = line[1:]
		}
		if strings.HasSuffix(line, "/") {
			r.dirOnly = true
			line = strings.TrimSuffix(line, "/")
		}
		if strings.HasPrefix(line, "/") {
			r.anchored = true
			line = strings.TrimPrefix(line, "/")
		}
		if !r.anchored && !strings.Contains(line, "/") {
			r.baseOnly = true
		}
		r.pattern = line
		m.rules = append(m.rules, r)
	}
}

func (m *Matcher) ShouldSkipDir(relPath, base string) bool {
	if base == "." || base == "" {
		return false
	}
	if !m.IncludeNoise && defaultIgnoredDirs[base] {
		return true
	}
	if !m.IncludeNoise && m.isHomeRoot && !strings.Contains(relPath, "/") && homeTopNoiseDirs[base] {
		return true
	}
	if !m.IncludeHidden && strings.HasPrefix(base, ".") && base != "." && base != ".." {
		return true
	}
	if !m.IncludeNoise && (strings.HasSuffix(base, ".xcodeproj") || strings.HasSuffix(base, ".xcworkspace") || strings.HasSuffix(base, ".xcassets") || strings.HasSuffix(base, ".app") || strings.HasSuffix(base, ".framework") || strings.HasSuffix(base, ".lproj") || strings.HasSuffix(base, ".bundle")) {
		return true
	}
	return m.matchGitignore(relPath, base, true)
}

// ShouldSkipFileName checks name/extension/gitignore WITHOUT requiring an lstat syscall.
func (m *Matcher) ShouldSkipFileName(relPath, base string) bool {
	return m.ShouldSkipFileNameWithExplicit(relPath, base, false)
}

// ShouldSkipFileNameWithExplicit allows explicitly targeted --ext / -g globs (and .jsonl/.log under --hidden) through noise filters.
func (m *Matcher) ShouldSkipFileNameWithExplicit(relPath, base string, explicitMatch bool) bool {
	if !m.IncludeHidden && strings.HasPrefix(base, ".") {
		return true
	}
	if !m.IncludeNoise && !explicitMatch {
		if defaultNoiseFiles[base] {
			return true
		}
		lower := strings.ToLower(base)
		if strings.HasSuffix(lower, ".min.js") || strings.HasSuffix(lower, ".min.css") ||
			strings.HasSuffix(lower, ".bundle.js") || strings.HasSuffix(lower, ".chunk.js") ||
			strings.HasSuffix(lower, ".generated.go") || strings.HasSuffix(lower, ".pb.go") ||
			strings.HasSuffix(lower, ".d.ts.map") {
			return true
		}
		ext := strings.ToLower(filepath.Ext(base))
		if defaultNoiseExts[ext] && !(m.IncludeHidden && (ext == ".jsonl" || ext == ".log")) {
			return true
		}
	}
	return m.matchGitignore(relPath, base, false)
}

func (m *Matcher) ShouldSkipFile(relPath, base string, size int64) bool {
	if m.ShouldSkipFileName(relPath, base) {
		return true
	}
	if !m.IncludeNoise && size > 4*1024*1024 {
		return true
	}
	return false
}

func (m *Matcher) matchGitignore(relPath, base string, isDir bool) bool {
	if len(m.rules) == 0 {
		return false
	}
	relPath = filepath.ToSlash(relPath)
	ignored := false
	for _, r := range m.rules {
		if r.dirOnly && !isDir {
			continue
		}
		targetRel := relPath
		if r.prefix != "" {
			if targetRel == r.prefix {
				continue
			}
			if !strings.HasPrefix(targetRel, r.prefix+"/") {
				continue
			}
			targetRel = targetRel[len(r.prefix)+1:]
		}
		var matched bool
		if r.baseOnly {
			matched, _ = filepath.Match(r.pattern, base)
		} else if r.anchored {
			matched, _ = filepath.Match(r.pattern, targetRel)
		} else {
			matched, _ = filepath.Match(r.pattern, targetRel)
			if !matched && strings.Contains(targetRel, "/") {
				parts := strings.Split(targetRel, "/")
				for i := range parts {
					sub := strings.Join(parts[i:], "/")
					if ok, _ := filepath.Match(r.pattern, sub); ok {
						matched = true
						break
					}
				}
			}
		}
		if matched {
			ignored = !r.negated
		}
	}
	return ignored
}

func IsBinary(sample []byte) bool {
	if len(sample) > 512 {
		sample = sample[:512]
	}
	return bytes.IndexByte(sample, 0) >= 0
}

// GitDirtyFiles returns relative paths modified in git for relevance boosting.
// Uses -uno so it stays fast (~15-70ms) even on 50k-file monorepos.
func GitDirtyFiles(root string) map[string]bool {
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		return nil
	}
	cmd := exec.Command("git", "-C", root, "status", "--porcelain", "-uno")
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return nil
	}
	res := make(map[string]bool)
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if len(line) < 4 {
			continue
		}
		p := strings.TrimSpace(line[3:])
		if idx := strings.Index(p, " -> "); idx >= 0 {
			p = p[idx+4:]
		}
		p = strings.Trim(p, `"`)
		res[filepath.ToSlash(p)] = true
	}
	return res
}
