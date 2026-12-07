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
	".mp3":         true,
	".mp4":         true,
	".mov":         true,
	".wav":         true,
	".m4a":         true,
	".m4v":         true,
	".aac":         true,
	".flac":        true,
	".ogg":         true,
	".opus":        true,
	".caf":         true,
	".aiff":        true,
	".aif":         true,
	".webm":        true,
	".mkv":         true,
	".avi":         true,
	".heic":        true,
	".heif":        true,
	".avif":        true,
	".tiff":        true,
	".tif":         true,
	".bmp":         true,
	".psd":         true,
	".xcf":         true,
	".sketch":      true,
	".fig":         true,
	".ipa":         true,
	".apk":         true,
	".aab":         true,
	".usdz":        true,
	".glb":         true,
	".gltf":        true,
	".fbx":         true,
	".blend":       true,
	".blend1":      true,
	".exr":         true,
	".hdr":         true,
	".sqlite":      true,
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

type ruleKind uint8

const (
	ruleGlob ruleKind = iota
	ruleExactBase
	ruleSuffixBase
	rulePrefixBase
	ruleExactPath
)

type rule struct {
	pattern  string
	lit      string // suffix or prefix literal for fast matching
	kind     ruleKind
	negated  bool
	dirOnly  bool
	anchored bool
	baseOnly bool
	prefix   string // relative directory prefix for nested .gitignore files
}

func hasGlobMeta(s string) bool {
	return strings.ContainsAny(s, "*?[\\")
}

func classifyRule(r *rule) {
	p := r.pattern
	if r.baseOnly {
		if !hasGlobMeta(p) {
			r.kind = ruleExactBase
			return
		}
		if strings.HasPrefix(p, "*") && !hasGlobMeta(p[1:]) {
			r.kind = ruleSuffixBase
			r.lit = p[1:]
			return
		}
		if strings.HasSuffix(p, "*") && !hasGlobMeta(p[:len(p)-1]) {
			r.kind = rulePrefixBase
			r.lit = p[:len(p)-1]
			return
		}
		r.kind = ruleGlob
		return
	}
	if r.anchored && !hasGlobMeta(p) {
		r.kind = ruleExactPath
		return
	}
	r.kind = ruleGlob
}

type Matcher struct {
	IncludeNoise  bool
	IncludeHidden bool
	isHomeRoot    bool
	isClaudeRoot  bool
	basePrefix    string // root path relative to enclosing git root (slash-separated, "" when at git root)
	rules         []rule
}

func joinSlash(a, b string) string {
	if a == "" || a == "." {
		return b
	}
	if b == "" || b == "." {
		return a
	}
	return a + "/" + b
}

func findEnclosingGitRoot(absRoot string) string {
	home, _ := os.UserHomeDir()
	cleanHome := ""
	if home != "" {
		cleanHome = filepath.Clean(home)
	}
	cur := filepath.Clean(absRoot)
	for {
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return cur
		}
		if cleanHome != "" && cur == cleanHome {
			return ""
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

func resolveGitInfoExclude(gitRoot string) string {
	dotGit := filepath.Join(gitRoot, ".git")
	fi, err := os.Stat(dotGit)
	if err != nil {
		return ""
	}
	if fi.IsDir() {
		return filepath.Join(dotGit, "info", "exclude")
	}
	raw, err := os.ReadFile(dotGit)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(line, "gitdir:") {
		return ""
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(gitRoot, gitDir)
	}
	gitDir = filepath.Clean(gitDir)
	if commonRaw, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		common := strings.TrimSpace(string(commonRaw))
		if common != "" {
			if !filepath.IsAbs(common) {
				common = filepath.Join(gitDir, common)
			}
			return filepath.Join(filepath.Clean(common), "info", "exclude")
		}
	}
	return filepath.Join(gitDir, "info", "exclude")
}

func New(root string, includeNoise, includeHidden bool) *Matcher {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		absRoot = filepath.Clean(root)
	} else {
		absRoot = filepath.Clean(absRoot)
	}
	isHome := false
	isClaude := false
	if home, herr := os.UserHomeDir(); herr == nil && home != "" {
		cleanHome := filepath.Clean(home)
		if absRoot == cleanHome {
			isHome = true
		}
		if absRoot == filepath.Join(cleanHome, ".claude") {
			isClaude = true
		}
	}
	m := &Matcher{
		IncludeNoise:  includeNoise,
		IncludeHidden: includeHidden,
		isHomeRoot:    isHome,
		isClaudeRoot:  isClaude,
	}
	if !includeNoise {
		gitRoot := findEnclosingGitRoot(absRoot)
		if gitRoot != "" && gitRoot != absRoot {
			if rel, rerr := filepath.Rel(gitRoot, absRoot); rerr == nil && rel != "." && !strings.HasPrefix(rel, "..") {
				m.basePrefix = filepath.ToSlash(rel)
				if excl := resolveGitInfoExclude(gitRoot); excl != "" {
					m.loadGitignore(excl, "")
				}
				// Load ancestor .gitignore / .tokgrepignore from gitRoot down to absRoot in precedence order
				parts := strings.Split(m.basePrefix, "/")
				curDir := gitRoot
				curPfx := ""
				m.loadGitignore(filepath.Join(curDir, ".gitignore"), curPfx)
				m.loadGitignore(filepath.Join(curDir, ".tokgrepignore"), curPfx)
				for _, seg := range parts {
					curDir = filepath.Join(curDir, seg)
					curPfx = joinSlash(curPfx, seg)
					m.loadGitignore(filepath.Join(curDir, ".gitignore"), curPfx)
					m.loadGitignore(filepath.Join(curDir, ".tokgrepignore"), curPfx)
				}
				return m
			}
		}
		if gitRoot == absRoot {
			if excl := resolveGitInfoExclude(gitRoot); excl != "" {
				m.loadGitignore(excl, "")
			}
		}
		m.loadGitignore(filepath.Join(absRoot, ".gitignore"), "")
		m.loadGitignore(filepath.Join(absRoot, ".tokgrepignore"), "")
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
		isClaudeRoot:  m.isClaudeRoot,
		basePrefix:    m.basePrefix,
		rules:         cp,
	}
	prefix := joinSlash(m.basePrefix, filepath.ToSlash(dirRel))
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
		classifyRule(&r)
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
	if !m.IncludeNoise && m.isClaudeRoot && relPath == "file-history" {
		return true
	}
	if !m.IncludeHidden && strings.HasPrefix(base, ".") && base != "." && base != ".." {
		return true
	}
	if !m.IncludeNoise && (strings.HasSuffix(base, ".xcodeproj") ||
		strings.HasSuffix(base, ".xcworkspace") ||
		strings.HasSuffix(base, ".xcassets") ||
		strings.HasSuffix(base, ".xcarchive") ||
		strings.HasSuffix(base, ".xcresult") ||
		strings.HasSuffix(base, ".xcframework") ||
		strings.HasSuffix(base, ".dSYM") ||
		strings.HasSuffix(base, ".app") ||
		strings.HasSuffix(base, ".framework") ||
		strings.HasSuffix(base, ".lproj") ||
		strings.HasSuffix(base, ".bundle")) {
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

func gitMatch(pattern, target string) bool {
	if !strings.Contains(pattern, "**") {
		ok, _ := filepath.Match(pattern, target)
		return ok
	}
	if strings.HasPrefix(pattern, "**/") {
		rest := pattern[3:]
		if gitMatch(rest, target) {
			return true
		}
		for i := 0; i < len(target); i++ {
			if target[i] == '/' && gitMatch(rest, target[i+1:]) {
				return true
			}
		}
		return false
	}
	if strings.HasSuffix(pattern, "/**") {
		pfx := strings.TrimSuffix(pattern, "/**")
		return target == pfx || strings.HasPrefix(target, pfx+"/")
	}
	parts := strings.SplitN(pattern, "/**/", 2)
	if len(parts) == 2 {
		if !strings.HasPrefix(target, parts[0]+"/") {
			return false
		}
		rem := target[len(parts[0])+1:]
		if gitMatch(parts[1], rem) {
			return true
		}
		for i := 0; i < len(rem); i++ {
			if rem[i] == '/' && gitMatch(parts[1], rem[i+1:]) {
				return true
			}
		}
		return false
	}
	ok, _ := filepath.Match(strings.ReplaceAll(pattern, "**", "*"), target)
	return ok
}

func (m *Matcher) matchGitignore(relPath, base string, isDir bool) bool {
	if len(m.rules) == 0 {
		return false
	}
	fullRel := joinSlash(m.basePrefix, filepath.ToSlash(relPath))
	ignored := false
	for i := range m.rules {
		r := &m.rules[i]
		if r.dirOnly && !isDir {
			continue
		}
		targetRel := fullRel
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
		switch r.kind {
		case ruleExactBase:
			matched = base == r.pattern
		case ruleSuffixBase:
			matched = strings.HasSuffix(base, r.lit)
		case rulePrefixBase:
			matched = strings.HasPrefix(base, r.lit)
		case ruleExactPath:
			matched = targetRel == r.pattern
		default:
			if r.baseOnly {
				matched = gitMatch(r.pattern, base)
			} else if r.anchored {
				matched = gitMatch(r.pattern, targetRel)
			} else {
				matched = gitMatch(r.pattern, targetRel)
				if !matched && strings.Contains(targetRel, "/") {
					for idx := 0; idx < len(targetRel); idx++ {
						if targetRel[idx] == '/' && gitMatch(r.pattern, targetRel[idx+1:]) {
							matched = true
							break
						}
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
