//go:build darwin || linux

package engine

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func startFIFOWriter(t *testing.T, path string, chunks [][]byte, pause time.Duration) <-chan struct{} {
	t.Helper()
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatalf("mkfifo %s: %v", path, err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		defer f.Close()
		for i, ch := range chunks {
			if i > 0 && pause > 0 {
				time.Sleep(pause)
			}
			if _, err := f.Write(ch); err != nil {
				return
			}
		}
	}()
	return done
}

func TestSearchAndReadBoundedFIFO(t *testing.T) {
	dir := t.TempDir()

	t.Run("multi_chunk_over_64k_and_eager_symbols", func(t *testing.T) {
		fifo := filepath.Join(dir, "stream.go")
		chunk1 := []byte("package stream\n\nfunc FirstFunc() {\n\t_ = 1\n}\n")
		chunk2 := []byte("func MidFunc() {\n\t_ = MidChunkNeedle\n}\n")
		chunk3 := append([]byte(strings.Repeat("// pad line for fifo growth test\n", 2200)), []byte("func TailNeedle() {}\n")...)
		done := startFIFOWriter(t, fifo, [][]byte{chunk1, chunk2, chunk3}, 5*time.Millisecond)

		res, err := Search(Options{
			Patterns: []string{"MidChunkNeedle|TailNeedle"},
			Paths:    []string{fifo},
			Mode:     ModeCompact,
		})
		<-done
		if err != nil {
			t.Fatalf("Search(fifo) error: %v", err)
		}
		if res.FilesMatched != 1 || res.TotalMatches != 2 {
			t.Fatalf("expected 1 file and 2 matches across FIFO chunks, got files=%d hits=%d", res.FilesMatched, res.TotalMatches)
		}
		gotMid, gotTailDef := false, false
		for _, m := range res.Files[0].Matches {
			if strings.Contains(m.Text, "MidChunkNeedle") {
				gotMid = true
			}
			if strings.Contains(m.Text, "TailNeedle") && m.IsDef {
				gotTailDef = true
			}
		}
		if !gotMid || !gotTailDef {
			t.Fatalf("expected both MidChunkNeedle and TailNeedle definition, got matches=%+v", res.Files[0].Matches)
		}
	})

	t.Run("zero_hit_fifo_does_not_reopen_in_fallback", func(t *testing.T) {
		fifo := filepath.Join(dir, "nomatch.go")
		done := startFIFOWriter(t, fifo, [][]byte{[]byte("package p\n"), []byte("func OtherSymbol() {}\n")}, 3*time.Millisecond)

		res, err := Search(Options{
			Patterns: []string{"DefinitelyMissingSymbol"},
			Paths:    []string{fifo},
			Mode:     ModeCompact,
		})
		<-done
		if err != nil {
			t.Fatalf("Search(fifo zero-hit) error: %v", err)
		}
		if res.FilesMatched != 0 || res.Fallback != nil {
			t.Fatalf("expected 0 matches and no fallback on consumed FIFO, got matched=%d fb=%+v", res.FilesMatched, res.Fallback)
		}
	})

	t.Run("bounds_binary_and_empty_fifo", func(t *testing.T) {
		exactPath := filepath.Join(dir, "exact.txt")
		want := bytes.Repeat([]byte("a"), 128)
		done1 := startFIFOWriter(t, exactPath, [][]byte{want[:50], want[50:]}, 3*time.Millisecond)
		got, _, ok := readFileBounded(exactPath, 128, nil, false)
		<-done1
		if !ok || !bytes.Equal(got, want) {
			t.Fatalf("expected exact maxBytes FIFO read to succeed, ok=%v len=%d", ok, len(got))
		}

		overPath := filepath.Join(dir, "over.txt")
		done2 := startFIFOWriter(t, overPath, [][]byte{bytes.Repeat([]byte("a"), 64), bytes.Repeat([]byte("b"), 65)}, 3*time.Millisecond)
		_, _, ok = readFileBounded(overPath, 128, nil, false)
		<-done2
		if ok {
			t.Fatalf("expected FIFO exceeding maxBytes by 1 byte to fail")
		}

		binPath := filepath.Join(dir, "bin.txt")
		done3 := startFIFOWriter(t, binPath, [][]byte{[]byte("plain-header"), []byte("later\x00nul")}, 3*time.Millisecond)
		_, _, ok = readFileBounded(binPath, 1024, nil, false)
		<-done3
		if ok {
			t.Fatalf("expected split-chunk binary FIFO to be rejected")
		}

		emptyPath := filepath.Join(dir, "empty.txt")
		done4 := startFIFOWriter(t, emptyPath, nil, 0)
		_, _, ok = readFileBounded(emptyPath, 1024, nil, false)
		<-done4
		if ok {
			t.Fatalf("expected empty FIFO to return ok=false")
		}

		// Exact 64KB initChunk boundary: must grow to maxBytes+1 to observe EOF without false overflow
		chunkPath := filepath.Join(dir, "exact64k.txt")
		want64k := bytes.Repeat([]byte("z"), 64*1024)
		done5 := startFIFOWriter(t, chunkPath, [][]byte{want64k}, 0)
		got64k, _, ok := readFileBounded(chunkPath, 64*1024, nil, false)
		<-done5
		if !ok || !bytes.Equal(got64k, want64k) {
			t.Fatalf("expected exact 64KB maxBytes FIFO read to succeed, ok=%v len=%d", ok, len(got64k))
		}

		// math.MaxInt64 maxBytes must not overflow maxBytes+1 and panic
		maxIntPath := filepath.Join(dir, "maxint.txt")
		done6 := startFIFOWriter(t, maxIntPath, [][]byte{[]byte("hello "), []byte("world")}, 2*time.Millisecond)
		gotMax, _, ok := readFileBounded(maxIntPath, math.MaxInt64, nil, false)
		<-done6
		if !ok || string(gotMax) != "hello world" {
			t.Fatalf("expected math.MaxInt64 FIFO read to succeed, ok=%v got=%q", ok, string(gotMax))
		}
	})

	t.Run("paired_concurrent_fifos_and_build_repo_map_fifo", func(t *testing.T) {
		f1 := filepath.Join(dir, "pair1.go")
		f2 := filepath.Join(dir, "pair2.go")
		if err := syscall.Mkfifo(f1, 0600); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(f2, 0600); err != nil {
			t.Fatal(err)
		}
		// Single writer opens f1, writes, then opens f2 BEFORE closing f1 (deadlocks if worker serializes rootFiles).
		writerDone := make(chan error, 1)
		go func() {
			w1, err := os.OpenFile(f1, os.O_WRONLY, 0)
			if err != nil {
				writerDone <- err
				return
			}
			_, _ = w1.Write([]byte("package a\nfunc PairFirst() {}\n"))
			w2, err := os.OpenFile(f2, os.O_WRONLY, 0)
			if err != nil {
				_ = w1.Close()
				writerDone <- err
				return
			}
			_, _ = w2.Write([]byte("package b\nfunc PairSecond() {}\n"))
			_ = w2.Close()
			_ = w1.Close()
			writerDone <- nil
		}()
		res, err := Search(Options{
			Patterns: []string{"PairFirst|PairSecond"},
			Paths:    []string{f1, f2},
			Mode:     ModeCompact,
		})
		if werr := <-writerDone; werr != nil {
			t.Fatalf("paired FIFO writer error: %v", werr)
		}
		if err != nil || res.FilesMatched != 2 || res.TotalMatches != 2 {
			t.Fatalf("expected 2 files/2 matches across paired FIFOs, got err=%v matched=%d hits=%d", err, res.FilesMatched, res.TotalMatches)
		}

		mapFifo := filepath.Join(dir, "map_stream.go")
		doneMap := startFIFOWriter(t, mapFifo, [][]byte{[]byte("package m\n"), []byte("func StreamMapped() {}\n")}, 2*time.Millisecond)
		entries, _, merr := BuildRepoMap(mapFifo, Options{})
		<-doneMap
		if merr != nil || len(entries) != 1 || len(entries[0].TopSyms) == 0 || entries[0].TopSyms[0] != "StreamMapped" {
			t.Fatalf("BuildRepoMap(fifo) failed: err=%v entries=%+v", merr, entries)
		}
	})
}
