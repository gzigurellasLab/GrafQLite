package wal

import "io"

// pageSize is the unit in which file systems write the data of a file.
const pageSize = 4096

// LostWrite reports whether the frame at offset is what a loss of power leaves
// of the last write to a file: the file has its new size, and a page of the
// write reads as zeros because its data was never stored. The frame has a
// header of the given length, ends at end, and does not match its checksum.
//
// A damaged frame before others is no lost write, so every page counts only for
// a frame at the end of the file. The end is not known if the header is lost.
func LostWrite(file io.ReaderAt, offset, header, end, size int64) (bool, error) {
	limit := offset + header
	if end == size {
		limit = size
	}
	for from := offset; from < min(limit, size); {
		to := min((from/pageSize+1)*pageSize, size)
		page := make([]byte, to-from)
		if _, err := file.ReadAt(page, from); err != nil {
			return false, err
		}
		if allZero(page) {
			return true, nil
		}
		from = to
	}
	return false, nil
}

func allZero(data []byte) bool {
	for _, b := range data {
		if b != 0 {
			return false
		}
	}
	return true
}
