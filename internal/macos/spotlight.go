package macos

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

type SpotlightOptions struct {
	Query        string
	InDir        string
	NameOnly     bool
	Recent       string // e.g., "10m", "2h", "7d"
	Kind         string // code, pdf, image, doc, app, dir
	Limit        int
	BudgetTokens int
}

type SpotlightHit struct {
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
}

func parseRecentSeconds(spec string) (int64, error) {
	spec = strings.TrimSpace(strings.ToLower(spec))
	if spec == "" {
		return 0, nil
	}
	unit := spec[len(spec)-1]
	valStr := spec[:len(spec)-1]
	val, err := strconv.ParseInt(valStr, 10, 64)
	if err != nil || val <= 0 {
		return 0, fmt.Errorf("invalid --recent duration %q (use e.g. 10m, 2h, 7d)", spec)
	}
	switch unit {
	case 's':
		return val, nil
	case 'm':
		return val * 60, nil
	case 'h':
		return val * 3600, nil
	case 'd':
		return val * 86400, nil
	default:
		return 0, fmt.Errorf("invalid --recent unit %q (use s, m, h, d)", string(unit))
	}
}

func kindClause(kind string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "":
		return "", nil
	case "code":
		return `kMDItemContentTypeTree == "public.source-code"`, nil
	case "pdf":
		return `kMDItemContentType == "com.adobe.pdf"`, nil
	case "image":
		return `kMDItemContentTypeTree == "public.image"`, nil
	case "doc":
		return `(kMDItemContentTypeTree == "public.text" || kMDItemContentType == "com.adobe.pdf" || kMDItemContentTypeTree == "org.openxmlformats.wordprocessingml.document")`, nil
	case "app":
		return `kMDItemContentType == "com.apple.application-bundle"`, nil
	case "dir", "folder":
		return `kMDItemContentType == "public.folder"`, nil
	default:
		return "", fmt.Errorf("unknown --kind %q (valid: code, pdf, image, doc, app, dir)", kind)
	}
}

func escapeMD(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

func expandExistingDir(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	if dir == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = home
	} else if strings.HasPrefix(dir, "~/") || strings.HasPrefix(dir, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, dir[2:])
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(absDir)
	if err != nil {
		return "", fmt.Errorf("--in path not accessible: %w", err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("--in path is not a directory: %s", absDir)
	}
	return absDir, nil
}

func matchesKindFS(path string, isDir bool, kind string) bool {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		return true
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch k {
	case "dir", "folder":
		return isDir
	case "app":
		return isDir && ext == ".app"
	case "pdf":
		return !isDir && ext == ".pdf"
	case "image":
		if isDir {
			return false
		}
		switch ext {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".heic", ".svg", ".bmp", ".tiff", ".tif", ".ico", ".icns":
			return true
		}
		return false
	case "doc":
		if isDir {
			return false
		}
		switch ext {
		case ".md", ".txt", ".pdf", ".docx", ".doc", ".rtf", ".pages", ".rst", ".org", ".csv":
			return true
		}
		return false
	case "code":
		if isDir {
			return false
		}
		switch ext {
		case ".go", ".swift", ".py", ".ts", ".tsx", ".js", ".jsx", ".rs", ".c", ".h", ".cc", ".cpp", ".hpp", ".m", ".mm", ".java", ".kt", ".kts", ".rb", ".sh", ".zsh", ".bash", ".sql", ".html", ".css", ".scss", ".json", ".yaml", ".yml", ".toml":
			return true
		}
		return false
	default:
		return false
	}
}

// Search runs macOS Spotlight (mdfind) on darwin and bounded filesystem search when --in is provided.
func Search(opts SpotlightOptions) (string, []SpotlightHit, float64, error) {
	return searchWithBackend(opts, runtime.GOOS == "darwin")
}

func searchWithBackend(opts SpotlightOptions, useSpotlight bool) (string, []SpotlightHit, float64, error) {
	start := time.Now()
	var clauses []string

	if opts.Query != "" {
		esc := escapeMD(opts.Query)
		if opts.NameOnly {
			clauses = append(clauses, fmt.Sprintf(`kMDItemFSName == "*%s*"cd`, esc))
		} else {
			clauses = append(clauses, fmt.Sprintf(`(kMDItemFSName == "*%s*"cd || kMDItemTextContent == "*%s*"cd)`, esc, esc))
		}
	}

	if opts.Recent != "" {
		secs, err := parseRecentSeconds(opts.Recent)
		if err != nil {
			return "", nil, 0, err
		}
		clauses = append(clauses, fmt.Sprintf(`kMDItemFSContentChangeDate >= $time.now(-%d)`, secs))
	}

	if opts.Kind != "" {
		kc, err := kindClause(opts.Kind)
		if err != nil {
			return "", nil, 0, err
		}
		clauses = append(clauses, kc)
	}

	if len(clauses) == 0 {
		return "", nil, 0, fmt.Errorf("tokgrep mac requires a query, --recent, or --kind")
	}

	absInDir, err := expandExistingDir(opts.InDir)
	if err != nil {
		return "", nil, 0, err
	}

	expr := strings.Join(clauses, " && ")
	var hits []SpotlightHit
	sourceTag := "spotlight"

	if useSpotlight {
		args := []string{}
		if absInDir != "" {
			args = append(args, "-onlyin", absInDir)
		}
		args = append(args, expr)

		cmd := exec.Command("/usr/bin/mdfind", args...)
		out, err := cmd.Output()
		if err != nil {
			if absInDir == "" {
				return "", nil, 0, fmt.Errorf("mdfind failed: %w", err)
			}
		} else {
			lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
			for _, raw := range lines {
				p := strings.TrimSpace(string(raw))
				if p == "" {
					continue
				}
				if !strings.Contains(absInDir, "Library") &&
					(strings.Contains(p, "/Library/Caches/") || strings.Contains(p, "/.Trash/") || strings.Contains(p, "/node_modules/")) {
					continue
				}
				fi, err := os.Stat(p)
				if err != nil {
					continue
				}
				hits = append(hits, SpotlightHit{
					Path:    p,
					Size:    fi.Size(),
					ModTime: fi.ModTime(),
				})
			}
			sort.Slice(hits, func(i, j int) bool {
				return hits[i].ModTime.After(hits[j].ModTime)
			})
		}
	} else if absInDir == "" {
		return "", nil, 0, fmt.Errorf("system-wide Spotlight index requires macOS; pass --in <dir> for bounded filesystem search on %s", runtime.GOOS)
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = 35
	}
	budgetTok := opts.BudgetTokens
	if budgetTok <= 0 {
		budgetTok = 1000
	}

	elapsed := float64(time.Since(start).Microseconds()) / 1000.0

	// If scoped to an --in directory excluded from Spotlight or running on non-darwin,
	// run a bounded filesystem walk honoring Query, Recent, and Kind.
	if len(hits) == 0 && absInDir != "" {
		hits = walkScopedFilesystem(absInDir, opts)
		if len(hits) > 0 {
			sort.Slice(hits, func(i, j int) bool { return hits[i].ModTime.After(hits[j].ModTime) })
			if useSpotlight {
				sourceTag = "fs_fallback(not_spotlight_indexed)"
			} else {
				sourceTag = "fs_walk"
			}
			elapsed = float64(time.Since(start).Microseconds()) / 1000.0
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# tokgrep mac:%s (%d hits, %.1fms) [%s]\n", sourceTag, len(hits), elapsed, expr)
	home, _ := os.UserHomeDir()
	shown := 0
	for i, h := range hits {
		if i >= limit {
			break
		}
		disp := h.Path
		if home != "" && strings.HasPrefix(disp, home) {
			disp = "~" + disp[len(home):]
		}
		line := fmt.Sprintf("  %s  %8s  %s\n", h.ModTime.Format("2006-01-02 15:04"), humanSize(h.Size), disp)
		if (len(b.String())+len(line)+3)/4 > budgetTok-30 {
			break
		}
		b.WriteString(line)
		shown++
	}
	if len(hits) > shown {
		fmt.Fprintf(&b, "... +%d more hits | narrow with --in <dir>, --kind, or --recent\n", len(hits)-shown)
	}
	return b.String(), hits, elapsed, nil
}

func walkScopedFilesystem(absInDir string, opts SpotlightOptions) []SpotlightHit {
	var hits []SpotlightHit
	var cutoff time.Time
	if opts.Recent != "" {
		if secs, err := parseRecentSeconds(opts.Recent); err == nil && secs > 0 {
			cutoff = time.Now().Add(-time.Duration(secs) * time.Second)
		}
	}
	lowQ := strings.ToLower(opts.Query)
	skipLibrary := !strings.Contains(absInDir, "Library")
	visited := 0
	_ = filepath.WalkDir(absInDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || visited > 30000 || p == absInDir {
			return nil
		}
		base := d.Name()
		isDir := d.IsDir()
		if isDir {
			switch base {
			case ".git", "node_modules", "DerivedData", "DerivedDataCache", "Intermediate", ".build", "Pods", ".Trash", "Caches", "__pycache__", ".venv", "venv":
				return filepath.SkipDir
			case "Library":
				if skipLibrary {
					return filepath.SkipDir
				}
			}
		}
		visited++
		if !matchesKindFS(p, isDir, opts.Kind) {
			return nil
		}
		if lowQ != "" && !strings.Contains(strings.ToLower(base), lowQ) && !strings.Contains(strings.ToLower(p), lowQ) {
			return nil
		}
		fi, serr := d.Info()
		if serr != nil {
			return nil
		}
		if !cutoff.IsZero() && fi.ModTime().Before(cutoff) {
			return nil
		}
		hits = append(hits, SpotlightHit{Path: p, Size: fi.Size(), ModTime: fi.ModTime()})
		if isDir && strings.EqualFold(opts.Kind, "app") && strings.HasSuffix(strings.ToLower(base), ".app") {
			return filepath.SkipDir
		}
		return nil
	})
	return hits
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fKB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%dB", n)
	}
}
