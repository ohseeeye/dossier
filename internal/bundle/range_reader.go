package bundle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/ohseeeye/oci"
)

const (
	// tailCacheSize is the size of the trailing window cached on first tail read.
	// 64 KiB covers the zip End-of-Central-Directory and most central directories
	// in a single HTTP Range request.
	tailCacheSize = 64 << 10

	// maxFallbackBlobSize caps full-blob fallback when a registry does not support HTTP Range.
	maxFallbackBlobSize = 64 << 20
)

// blobRangeReaderAt implements io.ReaderAt over oci.Reader.GetBlobRange,
// enabling archive/zip.NewReader to read zip central directories and individual
// entries selectively over HTTP Range requests.
type blobRangeReaderAt struct {
	ctx    context.Context
	reg    oci.Reader
	repo   string
	digest oci.Digest
	size   int64

	mu         sync.Mutex
	tailOffset int64
	tailData   []byte
	fullData   []byte
	rangeCalls int
}

func newBlobRangeReaderAt(ctx context.Context, reg oci.Reader, repo string, digest oci.Digest, size int64) *blobRangeReaderAt {
	return &blobRangeReaderAt{
		ctx:        ctx,
		reg:        reg,
		repo:       repo,
		digest:     digest,
		size:       size,
		tailOffset: -1,
	}
}

// RangeCalls returns how many upstream GetBlobRange calls were issued (useful for tests/metrics).
func (r *blobRangeReaderAt) RangeCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rangeCalls
}

func (r *blobRangeReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	if off >= r.size {
		return 0, io.EOF
	}

	want := int64(len(p))
	hitEOF := false
	if off+want > r.size {
		want = r.size - off
		hitEOF = true
	}

	// Serve from full fallback buffer if already populated.
	r.mu.Lock()
	if r.fullData != nil {
		n := copy(p[:want], r.fullData[off:off+want])
		r.mu.Unlock()
		if hitEOF {
			return n, io.EOF
		}
		return n, nil
	}
	// Serve from tail cache if covered.
	if r.tailOffset >= 0 && off >= r.tailOffset && off+want <= r.size {
		rel := off - r.tailOffset
		n := copy(p[:want], r.tailData[rel:rel+want])
		r.mu.Unlock()
		if hitEOF {
			return n, io.EOF
		}
		return n, nil
	}
	r.mu.Unlock()

	// If reading near the end of the blob and tail cache isn't loaded yet,
	// fetch the trailing window once so zip EOCD + central directory coalesce.
	tailStart := max(r.size-tailCacheSize, 0)
	if off >= tailStart {
		data, err := r.fetchRange(tailStart, r.size)
		if err == nil {
			r.mu.Lock()
			r.tailOffset = tailStart
			r.tailData = data
			if tailStart == 0 {
				r.fullData = data
			}
			rel := off - tailStart
			n := copy(p[:want], data[rel:rel+want])
			r.mu.Unlock()
			if hitEOF {
				return n, io.EOF
			}
			return n, nil
		}
		// Fall through to full-blob fallback if range requests fail.
		return r.readAtFallback(p, off, want, hitEOF)
	}

	data, err := r.fetchRange(off, off+want)
	if err != nil {
		return r.readAtFallback(p, off, want, hitEOF)
	}
	n := copy(p[:want], data)
	if int64(n) < want {
		return n, io.ErrUnexpectedEOF
	}
	if hitEOF {
		return n, io.EOF
	}
	return n, nil
}

func (r *blobRangeReaderAt) fetchRange(start, end int64) ([]byte, error) {
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}

	r.mu.Lock()
	r.rangeCalls++
	r.mu.Unlock()

	br, err := r.reg.GetBlobRange(ctx, r.repo, r.digest, start, end)
	if err != nil {
		return nil, err
	}
	defer func() { _ = br.Close() }()

	expected := end - start
	data, err := io.ReadAll(io.LimitReader(br, expected+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != expected {
		// Some registries ignore Range and return the entire blob.
		if start == 0 && int64(len(data)) >= expected {
			return data[:expected], nil
		}
		return nil, fmt.Errorf("unexpected range response size: got %d, want %d", len(data), expected)
	}
	return data, nil
}

func (r *blobRangeReaderAt) readAtFallback(p []byte, off, want int64, hitEOF bool) (int, error) {
	if r.size > maxFallbackBlobSize {
		return 0, fmt.Errorf("registry range request failed and blob size %d exceeds fallback limit", r.size)
	}

	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	br, err := r.reg.GetBlob(ctx, r.repo, r.digest)
	if err != nil {
		return 0, fmt.Errorf("fallback full blob fetch: %w", err)
	}
	defer func() { _ = br.Close() }()

	all, err := io.ReadAll(io.LimitReader(br, maxFallbackBlobSize+1))
	if err != nil {
		return 0, fmt.Errorf("read full blob: %w", err)
	}
	if int64(len(all)) > maxFallbackBlobSize {
		return 0, fmt.Errorf("blob exceeds maximum fallback size")
	}

	r.mu.Lock()
	r.fullData = all
	r.mu.Unlock()

	if off >= int64(len(all)) {
		return 0, io.EOF
	}
	end := min(off+want, int64(len(all)))
	n := copy(p, all[off:end])
	if hitEOF || end == int64(len(all)) {
		return n, io.EOF
	}
	return n, nil
}
