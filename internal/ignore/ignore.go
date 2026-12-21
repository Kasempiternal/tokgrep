package ignore

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var defaultIgnoredDirs = map[string]bool{
	".git":          true,
	".hg":           true,
	".svn":          true,
	"node_modules":              true,
	"DerivedData":               true,
	"DerivedDataCache":          true,
	"Intermediate":              true,
	".build":                    true,
	".swiftpm":                  true,
	"Pods":                      true,
	"Carthage":                  true,
	"target":                    true,
	"dist":                      true,
	"build":                     true,
	".next":                     true,
	".nuxt":                     true,
	".turbo":                    true,
	".vercel":                   true,
	".cache":                    true,
	"__pycache__":               true,
	".pytest_cache":             true,
	".mypy_cache":               true,
	".ruff_cache":               true,
	".venv":                     true,
	"venv":                      true,
	"env":                       true,
	"coverage":                  true,
	".nyc_output":               true,
	".gradle":                   true,
	".idea":                     true,
	".vscode":                   true,
	".vs":                       true,
	"vendor":                    true,
	"xcuserdata":                true,
	"CloudStorage":              true,
	".Trash":                    true,
	"$RECYCLE.BIN":              true,
	"System Volume Information": true,
}

var homeTopNoiseDirs = map[string]bool{
	"Library":      true,
	"Applications": true,
	"Movies":       true,
	"Music":        true,
	"Pictures":     true,
	"Public":       true,
	"AppData":      true,
	"OneDrive":     true,
	"Downloads":    true,
	"Videos":       true,
	"Contacts":     true,
	"Favorites":    true,
	"Links":        true,
	"Saved Games":  true,
	"Searches":     true,
	"3D Objects":   true,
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
	".usdc":        true,
	".glb":         true,
	".gltf":        true,
	".fbx":         true,
	".blend":       true,
	".blend1":      true,
	".exr":         true,
	".hdr":         true,
	".dds":         true,
	".tga":         true,
	".ktx":         true,
	".ktx2":        true,
	".obj":         true,
	".stl":         true,
	".ply":         true,
	".vdb":         true,
	".abc":         true,
	".udd":         true,
	".uasset":      true,
	".umap":        true,
	".ubulk":       true,
	".uexp":        true,
	".upk":         true,
	".pak":         true,
	".utoc":        true,
	".ucas":        true,
	".sqlite":      true,
	".sqlite3":     true,
	".db":          true,
	".db-wal":      true,
	".db-shm":      true,
	".o":           true,
	".a":           true,
	".so":          true,
	".dylib":       true,
	".dll":         true,
	".exe":         true,
	".pdb":         true,
	".lib":         true,
	".exp":         true,
	".ilk":         true,
	".pch":         true,
	".ipch":        true,
	".msi":         true,
	".cab":         true,
	".pyc":         true,
	".pyo":         true,
	".pyd":         true,
	".class":       true,
	".jar":         true,
	".wasm":        true,
	".pbxproj":     true,
	".xcworkspacedata": true,
	".nib":         true,
	".storyboardc": true,
	".car":         true,
	".parquet":     true,
	".arrow":       true,
	".safetensors": true,
	".npy":         true,
	".npz":         true,
	".bin":         true,
	".pt":          true,
	".pth":         true,
	".onnx":        true,
	".sha256":      true,
	".sha512":      true,
	".sha1":        true,
	".md5":         true,
}

type ruleKind uint8

const (
	ruleGlob ruleKind = iota
	ruleExactBase
	ruleSuffixBase
	rulePrefixBase
	ruleContainsBase
	rulePrefixSuffixBase
	ruleExactPath
	ruleExactSubpath
	rulePrefixTree
	ruleContainsTree
)

type rule struct {
	idx      int
	pattern  string
	lit      string // primary literal (suffix, prefix, substring, or "/pattern")
	lit2     string // secondary literal for prefix*suffix or tree match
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

func isSimpleExtLit(lit string) bool {
	return len(lit) >= 2 && lit[0] == '.' && strings.IndexByte(lit[1:], '.') < 0 && strings.IndexByte(lit, '/') < 0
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
		if len(p) >= 3 && p[0] == '*' && p[len(p)-1] == '*' && !hasGlobMeta(p[1:len(p)-1]) {
			r.kind = ruleContainsBase
			r.lit = p[1 : len(p)-1]
			return
		}
		if before, after, ok := strings.Cut(p, "*"); ok && !hasGlobMeta(before) && !hasGlobMeta(after) {
			r.kind = rulePrefixSuffixBase
			r.lit = before
			r.lit2 = after
			return
		}
		r.kind = ruleGlob
		return
	}
	if strings.HasPrefix(p, "**/") && strings.HasSuffix(p, "/**") && len(p) > 6 {
		mid := p[3 : len(p)-3]
		if !hasGlobMeta(mid) && mid != "" {
			r.kind = ruleContainsTree
			r.lit = mid
			r.lit2 = "/" + mid
			return
		}
	}
	if strings.HasSuffix(p, "/**") && len(p) > 3 {
		pfx := p[:len(p)-3]
		if !hasGlobMeta(pfx) && pfx != "" {
			r.kind = rulePrefixTree
			r.lit = pfx
			r.lit2 = pfx + "/"
			return
		}
	}
	if strings.HasPrefix(p, "**/") && len(p) > 3 {
		rest := p[3:]
		if !hasGlobMeta(rest) {
			if !strings.Contains(rest, "/") {
				r.baseOnly = true
				r.pattern = rest
				r.kind = ruleExactBase
				return
			}
			r.anchored = false
			r.pattern = rest
			r.kind = ruleExactSubpath
			r.lit = "/" + rest
			return
		}
	}
	if r.anchored && !hasGlobMeta(p) {
		r.kind = ruleExactPath
		return
	}
	if !r.anchored && !hasGlobMeta(p) {
		r.kind = ruleExactSubpath
		r.lit = "/" + p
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
	nextIdx       int
	hasNegation   bool
	indexedFrozen bool
	// Read-only O(1) maps populated only from root (prefix == "") non-negated rules in New().
	exactDir      map[string]int
	exactFile     map[string]int
	extDir        map[string]int
	extFile       map[string]int
	slowDirRules  []rule
	slowFileRules []rule
}

func joinSlash(a, b string) string {
	if a == "" || a == "." {
		if b == "." {
			return ""
		}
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
				m.indexedFrozen = true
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
	m.indexedFrozen = true
	return m
}

// ExtendWithDir returns a child Matcher if dirAbs contains a nested .gitignore or .tokgrepignore.
func (m *Matcher) ExtendWithDir(dirAbs, dirRel string, hasGitignore, hasTokgrepignore bool) *Matcher {
	if m.IncludeNoise || (!hasGitignore && !hasTokgrepignore) {
		return m
	}
	cpDir := make([]rule, len(m.slowDirRules))
	copy(cpDir, m.slowDirRules)
	cpFile := make([]rule, len(m.slowFileRules))
	copy(cpFile, m.slowFileRules)
	child := &Matcher{
		IncludeNoise:  m.IncludeNoise,
		IncludeHidden: m.IncludeHidden,
		isHomeRoot:    m.isHomeRoot,
		isClaudeRoot:  m.isClaudeRoot,
		basePrefix:    m.basePrefix,
		nextIdx:       m.nextIdx,
		hasNegation:   m.hasNegation,
		indexedFrozen: true,
		exactDir:      m.exactDir,
		exactFile:     m.exactFile,
		extDir:        m.extDir,
		extFile:       m.extFile,
		slowDirRules:  cpDir,
		slowFileRules: cpFile,
	}
	prefix := joinSlash(m.basePrefix, toSlashFast(dirRel))
	if hasGitignore {
		child.loadGitignore(filepath.Join(dirAbs, ".gitignore"), prefix)
	}
	if hasTokgrepignore {
		child.loadGitignore(filepath.Join(dirAbs, ".tokgrepignore"), prefix)
	}
	return child
}

func (m *Matcher) addRule(r rule) {
	r.idx = m.nextIdx
	m.nextIdx++
	if r.negated {
		m.hasNegation = true
	}
	if !m.indexedFrozen && !r.negated && r.prefix == "" {
		if r.kind == ruleExactBase {
			if m.exactDir == nil {
				m.exactDir = make(map[string]int, 32)
			}
			m.exactDir[r.pattern] = r.idx
			if !r.dirOnly {
				if m.exactFile == nil {
					m.exactFile = make(map[string]int, 32)
				}
				m.exactFile[r.pattern] = r.idx
			}
			return
		}
		if r.kind == ruleSuffixBase && isSimpleExtLit(r.lit) {
			if m.extDir == nil {
				m.extDir = make(map[string]int, 16)
			}
			m.extDir[r.lit] = r.idx
			if !r.dirOnly {
				if m.extFile == nil {
					m.extFile = make(map[string]int, 16)
				}
				m.extFile[r.lit] = r.idx
			}
			return
		}
	}
	m.slowDirRules = append(m.slowDirRules, r)
	if !r.dirOnly {
		m.slowFileRules = append(m.slowFileRules, r)
	}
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
		m.addRule(r)
	}
}

func (m *Matcher) ShouldSkipDir(relPath, base string) bool {
	if base == "." || base == "" {
		return false
	}
	if !m.IncludeNoise && defaultIgnoredDirs[base] {
		return true
	}
	if !m.IncludeNoise && m.isHomeRoot && !strings.Contains(toSlashFast(relPath), "/") && homeTopNoiseDirs[base] {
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

func toSlashFast(p string) string {
	if filepath.Separator == '/' {
		return p
	}
	return filepath.ToSlash(p)
}

func hasSuffixFoldASCII(s, lowerSuffix string) bool {
	if len(s) < len(lowerSuffix) {
		return false
	}
	tail := s[len(s)-len(lowerSuffix):]
	for i := 0; i < len(lowerSuffix); i++ {
		c := tail[i]
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		if c != lowerSuffix[i] {
			return false
		}
	}
	return true
}

func lastExtLower(base string) string {
	dot := strings.LastIndexByte(base, '.')
	if dot < 0 || dot == len(base)-1 {
		return ""
	}
	ext := base[dot:]
	for i := 1; i < len(ext); i++ {
		if ext[i] >= 'A' && ext[i] <= 'Z' {
			return strings.ToLower(ext)
		}
	}
	return ext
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
		ext := lastExtLower(base)
		if ext != "" {
			if defaultNoiseExts[ext] && !(m.IncludeHidden && (ext == ".jsonl" || ext == ".log")) {
				return true
			}
			if (ext == ".js" && (hasSuffixFoldASCII(base, ".min.js") || hasSuffixFoldASCII(base, ".bundle.js") || hasSuffixFoldASCII(base, ".chunk.js"))) ||
				(ext == ".css" && hasSuffixFoldASCII(base, ".min.css")) ||
				(ext == ".go" && (hasSuffixFoldASCII(base, ".generated.go") || hasSuffixFoldASCII(base, ".pb.go"))) ||
				(ext == ".map" && hasSuffixFoldASCII(base, ".d.ts.map")) {
				return true
			}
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
	if p0, p1, ok := strings.Cut(pattern, "/**/"); ok {
		if !strings.HasPrefix(target, p0+"/") {
			return false
		}
		rem := target[len(p0)+1:]
		if gitMatch(p1, rem) {
			return true
		}
		for i := 0; i < len(rem); i++ {
			if rem[i] == '/' && gitMatch(p1, rem[i+1:]) {
				return true
			}
		}
		return false
	}
	ok, _ := filepath.Match(strings.ReplaceAll(pattern, "**", "*"), target)
	return ok
}

func matchSlowRule(r *rule, targetRel, base string) bool {
	switch r.kind {
	case ruleExactBase:
		return base == r.pattern
	case ruleSuffixBase:
		return strings.HasSuffix(base, r.lit)
	case rulePrefixBase:
		return strings.HasPrefix(base, r.lit)
	case ruleContainsBase:
		return strings.Contains(base, r.lit)
	case rulePrefixSuffixBase:
		return len(base) >= len(r.lit)+len(r.lit2) && strings.HasPrefix(base, r.lit) && strings.HasSuffix(base, r.lit2)
	case ruleExactPath:
		return targetRel == r.pattern
	case ruleExactSubpath:
		return targetRel == r.pattern || strings.HasSuffix(targetRel, r.lit)
	case rulePrefixTree:
		if targetRel == r.lit || strings.HasPrefix(targetRel, r.lit2) {
			return true
		}
		if !r.anchored {
			return strings.Contains(targetRel, "/"+r.lit2) || strings.HasSuffix(targetRel, "/"+r.lit)
		}
		return false
	case ruleContainsTree:
		return targetRel == r.lit ||
			strings.HasPrefix(targetRel, r.lit+"/") ||
			strings.HasSuffix(targetRel, r.lit2) ||
			strings.Contains(targetRel, r.lit2+"/")
	default:
		if r.baseOnly {
			return gitMatch(r.pattern, base)
		}
		if r.anchored {
			return gitMatch(r.pattern, targetRel)
		}
		if gitMatch(r.pattern, targetRel) {
			return true
		}
		if strings.IndexByte(targetRel, '/') >= 0 {
			for idx := 0; idx < len(targetRel); idx++ {
				if targetRel[idx] == '/' && gitMatch(r.pattern, targetRel[idx+1:]) {
					return true
				}
			}
		}
		return false
	}
}

func (m *Matcher) matchGitignore(relPath, base string, isDir bool) bool {
	if m.nextIdx == 0 {
		return false
	}
	bestIdx := -1
	ignored := false

	var exactMap, extMap map[string]int
	var slowRules []rule
	if isDir {
		exactMap = m.exactDir
		extMap = m.extDir
		slowRules = m.slowDirRules
	} else {
		exactMap = m.exactFile
		extMap = m.extFile
		slowRules = m.slowFileRules
	}

	if exactMap != nil {
		if idx, ok := exactMap[base]; ok && idx > bestIdx {
			bestIdx = idx
			ignored = true
		}
	}
	if extMap != nil {
		if dot := strings.LastIndexByte(base, '.'); dot >= 0 && dot < len(base)-1 {
			if idx, ok := extMap[base[dot:]]; ok && idx > bestIdx {
				bestIdx = idx
				ignored = true
			}
		}
	}
	if ignored && !m.hasNegation {
		return true
	}
	if len(slowRules) == 0 {
		return ignored
	}

	fullRel := toSlashFast(relPath)
	if m.basePrefix != "" {
		fullRel = joinSlash(m.basePrefix, fullRel)
	}
	for i := len(slowRules) - 1; i >= 0; i-- {
		r := &slowRules[i]
		if r.idx <= bestIdx {
			break
		}
		targetRel := fullRel
		if r.prefix != "" {
			if targetRel == r.prefix || len(targetRel) <= len(r.prefix) ||
				!strings.HasPrefix(targetRel, r.prefix) || targetRel[len(r.prefix)] != '/' {
				continue
			}
			targetRel = targetRel[len(r.prefix)+1:]
		}
		if matchSlowRule(r, targetRel, base) {
			return !r.negated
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

type dirtyCacheEntry struct {
	at    time.Time
	files map[string]bool
}

var (
	dirtyCacheMu      sync.Mutex
	dirtyCache        = make(map[string]dirtyCacheEntry)
	dirtyInFlight     = make(map[string]bool)
	asyncDirtyEnabled atomic.Bool
)

const dirtyCacheTTL = 2 * time.Second

// EnableAsyncDirtyRefresh enables non-blocking background git status priming for long-lived MCP servers.
func EnableAsyncDirtyRefresh() {
	asyncDirtyEnabled.Store(true)
}

// TriggerAsyncDirtyRefresh starts at most one detached git status refresh per repo when async refresh is enabled.
func TriggerAsyncDirtyRefresh(root string) {
	if !asyncDirtyEnabled.Load() {
		return
	}
	key := filepath.Clean(root)
	if _, err := os.Stat(filepath.Join(key, ".git")); err != nil {
		return
	}
	dirtyCacheMu.Lock()
	if ent, ok := dirtyCache[key]; ok && time.Since(ent.at) < dirtyCacheTTL {
		dirtyCacheMu.Unlock()
		return
	}
	if dirtyInFlight[key] {
		dirtyCacheMu.Unlock()
		return
	}
	dirtyInFlight[key] = true
	dirtyCacheMu.Unlock()

	go func() {
		defer func() {
			dirtyCacheMu.Lock()
			delete(dirtyInFlight, key)
			dirtyCacheMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = GitDirtyFilesContext(ctx, key)
	}()
}

// GitDirtyFilesCachedOnly returns a recently cached git dirty map (within 2s) without spawning git.
func GitDirtyFilesCachedOnly(root string) (map[string]bool, bool) {
	key := filepath.Clean(root)
	dirtyCacheMu.Lock()
	ent, ok := dirtyCache[key]
	dirtyCacheMu.Unlock()
	if ok && time.Since(ent.at) < dirtyCacheTTL {
		return ent.files, true
	}
	return nil, false
}

// GitDirtyFiles returns relative paths modified in git for relevance boosting.
// Uses -uno so it stays fast (~15-70ms) even on 50k-file monorepos.
func GitDirtyFiles(root string) map[string]bool {
	return GitDirtyFilesContext(context.Background(), root)
}

// GitDirtyFilesContext cancels the git status subprocess immediately if ctx expires.
func GitDirtyFilesContext(ctx context.Context, root string) map[string]bool {
	if cached, ok := GitDirtyFilesCachedOnly(root); ok {
		return cached
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		return nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", root, "status", "--porcelain", "-uno")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var res map[string]bool
	if len(out) > 0 {
		res = make(map[string]bool)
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
	}
	if ctx.Err() == nil {
		key := filepath.Clean(root)
		dirtyCacheMu.Lock()
		if len(dirtyCache) > 64 {
			clear(dirtyCache)
		}
		dirtyCache[key] = dirtyCacheEntry{at: time.Now(), files: res}
		dirtyCacheMu.Unlock()
	}
	return res
}
