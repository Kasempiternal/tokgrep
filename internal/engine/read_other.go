//go:build !darwin && !linux

package engine

import "os"

func readFileBounded(path string, maxBytes int64, buf []byte, isRegular bool) ([]byte, []byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, buf, false
	}
	defer f.Close()

	return readFromReaderBounded(f, func() (int64, bool) {
		fi, serr := f.Stat()
		if serr != nil {
			return 0, false
		}
		return fi.Size(), true
	}, maxBytes, buf, isRegular)
}
