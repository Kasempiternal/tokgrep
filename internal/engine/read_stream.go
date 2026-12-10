package engine

import (
	"io"
	"math"

	"github.com/kasempiternal/tokgrep/internal/ignore"
)

const readInitChunk = 64 * 1024

// streamReadLimit returns the smallest buffer length needed to detect overflow (> maxBytes)
// without int/int64 wraparound, or 0 when maxBytes is unbounded or >= math.MaxInt.
func streamReadLimit(maxBytes int64) int {
	if maxBytes <= 0 || maxBytes >= int64(math.MaxInt) {
		return 0
	}
	return int(maxBytes) + 1
}

// growStreamBuf doubles buf capacity up to limit (when limit > 0) while preserving buf[:total].
func growStreamBuf(buf []byte, total, limit int) ([]byte, bool) {
	curCap := cap(buf)
	var nextCap int
	if curCap < readInitChunk/2 {
		nextCap = readInitChunk
	} else if curCap > math.MaxInt/2 {
		nextCap = math.MaxInt
	} else {
		nextCap = curCap * 2
	}
	if limit > 0 && nextCap > limit {
		nextCap = limit
	}
	if nextCap <= total {
		return buf, false
	}
	grown := make([]byte, nextCap)
	copy(grown, buf[:total])
	return grown, true
}

func readStreamFromReader(r io.Reader, n int, maxBytes int64, buf []byte) ([]byte, []byte, bool) {
	limit := streamReadLimit(maxBytes)
	total := n
	buf = buf[:cap(buf)]
	zeroReads := 0
	for {
		if total == len(buf) {
			var ok bool
			buf, ok = growStreamBuf(buf, total, limit)
			if !ok {
				return nil, buf, false
			}
		}
		readEnd := len(buf)
		if limit > 0 && readEnd > limit {
			readEnd = limit
		}
		k, rerr := r.Read(buf[total:readEnd])
		if k > 0 {
			zeroReads = 0
			prevTotal := total
			total += k
			if prevTotal < 512 && ignore.IsBinary(buf[prevTotal:min(total, 512)]) {
				return nil, buf, false
			}
			if maxBytes > 0 && int64(total) > maxBytes {
				return nil, buf, false
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, buf, false
		}
		if k == 0 {
			zeroReads++
			if zeroReads >= 16 {
				break
			}
		}
	}
	return buf[:total], buf, true
}

func readFromReaderBounded(r io.Reader, statSize func() (int64, bool), maxBytes int64, buf []byte, isRegular bool) ([]byte, []byte, bool) {
	if cap(buf) < readInitChunk {
		buf = make([]byte, 0, readInitChunk)
	}
	first := buf[:readInitChunk]
	var n int
	var err error
	for zeroReads := 0; zeroReads < 16; zeroReads++ {
		n, err = r.Read(first)
		if n > 0 || err != nil {
			break
		}
	}
	if n == 0 || (err != nil && err != io.EOF) {
		return nil, buf, false
	}
	if ignore.IsBinary(first[:min(n, 512)]) {
		return nil, buf, false
	}
	if maxBytes > 0 && int64(n) > maxBytes {
		return nil, buf, false
	}
	if err == io.EOF {
		return first[:n], buf, true
	}
	if !isRegular {
		return readStreamFromReader(r, n, maxBytes, buf)
	}
	sz, ok := statSize()
	if !ok {
		return nil, buf, false
	}
	if sz <= int64(n) {
		return first[:n], buf, true
	}
	if (maxBytes > 0 && sz > maxBytes) || sz > int64(math.MaxInt) {
		return nil, buf, false
	}
	if int64(cap(buf)) < sz {
		buf = make([]byte, sz)
		copy(buf, first[:n])
	} else {
		buf = buf[:sz]
	}
	rem, rerr := io.ReadFull(r, buf[n:])
	if rerr != nil && rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
		return nil, buf, false
	}
	return buf[:n+rem], buf, true
}
