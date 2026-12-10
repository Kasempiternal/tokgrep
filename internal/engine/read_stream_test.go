package engine

import (
	"bytes"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type scriptedRead struct {
	data []byte
	err  error
}

type scriptedReader struct {
	steps []scriptedRead
	idx   int
}

func (sr *scriptedReader) Read(p []byte) (int, error) {
	if sr.idx >= len(sr.steps) {
		return 0, io.EOF
	}
	st := sr.steps[sr.idx]
	sr.idx++
	n := copy(p, st.data)
	return n, st.err
}

func TestReadFromReaderBoundedAndMultiExplicitLargeFiles(t *testing.T) {
	// Stream path (used by read_other.go): zero-byte nil reads, data+EOF, split binary, maxBytes bounds & math.MaxInt64
	r1 := &scriptedReader{steps: []scriptedRead{
		{nil, nil},
		{[]byte("alpha-"), nil},
		{nil, nil},
		{[]byte("beta"), io.EOF},
	}}
	got, _, ok := readFromReaderBounded(r1, nil, math.MaxInt64, nil, false)
	if !ok || string(got) != "alpha-beta" {
		t.Fatalf("stream with zero-reads + math.MaxInt64 failed: ok=%v got=%q", ok, string(got))
	}

	rOver := &scriptedReader{steps: []scriptedRead{{[]byte("12345"), nil}, {[]byte("6"), io.EOF}}}
	if _, _, ok := readFromReaderBounded(rOver, nil, 5, nil, false); ok {
		t.Fatal("expected maxBytes+1 stream to fail")
	}

	rBin := &scriptedReader{steps: []scriptedRead{{[]byte("text"), nil}, {[]byte("x\x00y"), io.EOF}}}
	if _, _, ok := readFromReaderBounded(rBin, nil, 1024, nil, false); ok {
		t.Fatal("expected split-chunk binary stream to fail")
	}

	// Regular >64KB reader path
	big := bytes.Repeat([]byte("a"), readInitChunk+1024)
	gotBig, _, ok := readFromReaderBounded(bytes.NewReader(big), func() (int64, bool) { return int64(len(big)), true }, int64(len(big)), nil, true)
	if !ok || !bytes.Equal(gotBig, big) {
		t.Fatalf("regular >64KB reader failed: ok=%v len=%d", ok, len(gotBig))
	}

	// Multiple explicit >4MB files must all receive the 32MB explicit-file cap (not silently skipped)
	tmp := t.TempDir()
	pad := strings.Repeat("x", 100) + "\n"
	body := strings.Repeat(pad, 45000) // ~4.55 MB (>4MB default dir-walk cap)
	f1 := filepath.Join(tmp, "big1.txt")
	f2 := filepath.Join(tmp, "big2.txt")
	if err := os.WriteFile(f1, []byte(body+"EXPLICIT_BIG_ONE\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte(body+"EXPLICIT_BIG_TWO\n"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := Search(Options{Patterns: []string{"EXPLICIT_BIG_"}, Paths: []string{f1, f2}, Mode: ModeCompact, NoFallback: true})
	if err != nil || res.FilesMatched != 2 || res.TotalMatches != 2 {
		t.Fatalf("expected 2 explicit >4MB files to both match, got err=%v matched=%d hits=%d", err, res.FilesMatched, res.TotalMatches)
	}
}
