package main

// Processing a large file of a connected bucket line by line. A file of the
// cluster is cut into chunks at line breaks when it is stored; an object is
// not ours to cut, so its parts are ranges and every part finds the line
// breaks itself: a line belongs to the part in which it begins.

import (
	"bufio"
	"context"
	"io"
)

// FileSlice is the range of a file whose lines a part reads as its input.
type FileSlice struct {
	File, Name     string
	Size, From, To int64
}

// slicesOf cuts a file into ranges of one size.
func slicesOf(f StoredFile, piece int64) []*FileSlice {
	var out []*FileSlice
	for from := int64(0); from < f.Size; from += piece {
		to := min(f.Size, from+piece)
		out = append(out, &FileSlice{File: f.ID, Name: f.Name, Size: f.Size, From: from, To: to})
	}
	return out
}

// lineReader reads the lines that begin in [from, to) of src.
type lineReader struct {
	src     *bufio.Reader
	pos, to int64
	done    bool
}

func newLineReader(src io.ReaderAt, size, from, to int64) (*lineReader, error) {
	at := max(0, from-1)
	r := &lineReader{src: bufio.NewReaderSize(io.NewSectionReader(src, at, size-at), 256<<10), pos: at, to: to}
	if from > 0 {
		// The end of the line before, unless it ends right here.
		for {
			b, err := r.src.ReadSlice('\n')
			r.pos += int64(len(b))
			if err == bufio.ErrBufferFull {
				continue
			}
			if err == io.EOF {
				r.done = true
			} else if err != nil {
				return nil, err
			}
			break
		}
	}
	r.done = r.done || r.pos >= to
	return r, nil
}

func (r *lineReader) Read(p []byte) (int, error) {
	if r.done || len(p) == 0 {
		if r.done {
			return 0, io.EOF
		}
		return 0, nil
	}
	n, err := r.src.Read(p)
	if end := r.pos + int64(n); end >= r.to {
		if i := indexByteFrom(p[:n], '\n', int(max(0, r.to-1-r.pos))); i >= 0 {
			n, r.done = i+1, true
			err = nil
		}
	}
	r.pos += int64(n)
	return n, err
}

type sliceInput struct {
	*lineReader
	stop context.CancelFunc
}

func (s sliceInput) Close() error { s.stop(); return nil }

// openSlice reads the lines of a part on the device.
func openSlice(ctx context.Context, base, key string, n Node, j Job, run *runner) (io.ReadCloser, error) {
	if run == nil {
		run = &runner{base: base, key: key, node: n, j: j}
	}
	ctx, stop := context.WithCancel(ctx)
	f := run.attachedRange(ctx, Attachment{File: j.Slice.File, Name: j.Slice.Name, Size: j.Slice.Size, Until: j.Slice.To})
	r, err := newLineReader(f, j.Slice.Size, j.Slice.From, j.Slice.To)
	if err != nil {
		stop()
		return nil, err
	}
	return sliceInput{r, stop}, nil
}
