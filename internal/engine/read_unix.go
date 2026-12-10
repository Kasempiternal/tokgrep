//go:build darwin || linux

package engine

import (
	"math"
	"syscall"

	"github.com/kasempiternal/tokgrep/internal/ignore"
)

func readFileBounded(path string, maxBytes int64, buf []byte, isRegular bool) ([]byte, []byte, bool) {
	var fd int
	var err error
	for {
		fd, err = syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		return nil, buf, false
	}
	defer syscall.Close(fd)

	// Single 64KB initial read covers 95%+ of source/config files in 3 raw syscalls with zero os.File/finalizer allocs.
	if cap(buf) < readInitChunk {
		buf = make([]byte, 0, readInitChunk)
	}
	first := buf[:readInitChunk]
	n := 0
	for {
		n, err = syscall.Read(fd, first)
		if err != syscall.EINTR {
			break
		}
	}
	if n <= 0 || err != nil {
		return nil, buf, false
	}
	if ignore.IsBinary(first[:min(n, 512)]) {
		return nil, buf, false
	}
	if maxBytes > 0 && int64(n) > maxBytes {
		return nil, buf, false
	}
	if isRegular && n < readInitChunk {
		return first[:n], buf, true
	}

	if !isRegular {
		limit := streamReadLimit(maxBytes)
		total := n
		buf = buf[:cap(buf)]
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
			k, rerr := syscall.Read(fd, buf[total:readEnd])
			if rerr == syscall.EINTR {
				continue
			}
			if k > 0 {
				prevTotal := total
				total += k
				if prevTotal < 512 && ignore.IsBinary(buf[prevTotal:min(total, 512)]) {
					return nil, buf, false
				}
				if maxBytes > 0 && int64(total) > maxBytes {
					return nil, buf, false
				}
			}
			if rerr != nil {
				return nil, buf, false
			}
			if k == 0 {
				break
			}
		}
		return buf[:total], buf, true
	}

	var st syscall.Stat_t
	if serr := syscall.Fstat(fd, &st); serr != nil {
		return nil, buf, false
	}
	sz := int64(st.Size)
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
	total := n
	for total < int(sz) {
		k, rerr := syscall.Read(fd, buf[total:])
		if rerr == syscall.EINTR {
			continue
		}
		if k > 0 {
			total += k
		}
		if rerr != nil {
			return nil, buf, false
		}
		if k == 0 {
			break
		}
	}
	return buf[:total], buf, true
}
