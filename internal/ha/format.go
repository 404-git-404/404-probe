package ha

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"time"

	"404-probe/internal/backup"
	"filippo.io/age"
	"github.com/klauspost/compress/zstd"
)

const (
	formatVersion    = 1
	baseLimit        = 32 << 30
	segmentLimit     = (1 << 30) + configLimit
	maxSequence      = 9999999999999999
	contentSHAHeader = "X-Amz-Meta-404-Probe-Ha-Sha256"
)

var (
	generationName         = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[a-f0-9]{4}$`)
	validDigest            = regexp.MustCompile(`^[a-f0-9]{64}$`)
	errSegment             = errors.New("invalid HA segment")
	errObjectEncoding      = errors.New("invalid HA object encoding")
	errDownloadInterrupted = errors.New("R2 object download interrupted")
)

type bodyReader struct {
	context.Context
	r   io.Reader
	err error
}

func (b *bodyReader) Read(buf []byte) (int, error) {
	if err := b.Context.Err(); err != nil {
		return 0, err
	}
	n, err := b.r.Read(buf)
	if err != nil && !errors.Is(err, io.EOF) && b.err == nil {
		b.err = err
	}
	return n, err
}

func (b *bodyReader) transportErr() error {
	if b.err == nil {
		return nil
	}
	if err := b.Context.Err(); err != nil {
		return err
	}
	return errDownloadInterrupted
}

type Head struct {
	Format     int        `json:"format"`
	Generation string     `json:"gen"`
	Term       uint64     `json:"term"`
	Nonce      string     `json:"nonce,omitempty"`
	SealedTerm uint64     `json:"sealed_term,omitempty"`
	Base       bool       `json:"base,omitempty"`
	FromGen    string     `json:"from_gen,omitempty"`
	FromSeq    uint64     `json:"from_seq,omitempty"`
	BaseSize   int64      `json:"base_size"`
	BaseSHA    string     `json:"base_sha256"`
	PageSize   int        `json:"page_size"`
	Schema     int        `json:"schema"`
	Created    time.Time  `json:"generated_at"`
	Published  time.Time  `json:"published_at"`
	RepairAt   *time.Time `json:"repaired_at,omitempty"`
}

func (h Head) valid() bool {
	return h.Format == formatVersion && generationName.MatchString(h.Generation) &&
		h.Term != 0 && h.Schema > 0 && !h.Created.IsZero() && !h.Published.IsZero() &&
		(h.SealedTerm == 0 || h.SealedTerm > h.Term) &&
		validPageSize(h.PageSize) && h.BaseSize > 0 && h.BaseSize <= baseLimit &&
		h.BaseSize%int64(h.PageSize) == 0 && validDigest.MatchString(h.BaseSHA) &&
		((h.Base && h.FromGen == "" && h.FromSeq == 0) ||
			(!h.Base && generationName.MatchString(h.FromGen) && h.FromGen < h.Generation && h.FromSeq <= maxSequence))
}

type segmentHeader struct {
	Format     int       `json:"format"`
	Term       uint64    `json:"term"`
	Generation string    `json:"gen"`
	Sequence   uint64    `json:"seq"`
	PageSize   int       `json:"page_size"`
	Pages      uint32    `json:"db_pages"`
	Previous   string    `json:"previous_sha256"`
	Created    time.Time `json:"generated_at"`
}

func baseKey(gen string) string { return "gen/" + gen + "/base" }

func segmentKey(gen string, seq uint64) string {
	return fmt.Sprintf("gen/%s/seg/%016d", gen, seq)
}

func configKey(term uint64) string { return fmt.Sprintf("config/%d", term) }

func putJSON(ctx context.Context, s settings, key string, headers http.Header, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.objects.Put(ctx, key, headers, bytes.NewReader(data), int64(len(data)), digest(data))
}

func getJSON(ctx context.Context, s settings, key string, value any) (http.Header, error) {
	in, headers, err := s.objects.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	src := &bodyReader{Context: ctx, r: in}
	raw, err := readLimited(src, configLimit)
	if err != nil {
		if tErr := src.transportErr(); tErr != nil {
			return nil, tErr
		}
		return nil, err
	}
	if err := json.Unmarshal(raw, value); err != nil {
		return nil, errors.New("invalid HA object JSON")
	}
	return headers, nil
}

func readHead(ctx context.Context, s settings) (Head, string, error) {
	var h Head
	headers, err := getJSON(ctx, s, "head", &h)
	if err != nil {
		return h, "", err
	}
	if !h.valid() || headers.Get("ETag") == "" {
		return Head{}, "", errors.New("invalid HA head")
	}
	return h, headers.Get("ETag"), nil
}

type stagedObject struct {
	*os.File
	size     int64
	wireSHA  string
	plainSHA string
}

func stageObject(ctx context.Context, dir string, s settings, check func(int64) error, write func(io.Writer) error) (obj stagedObject, resultErr error) {
	file, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return obj, err
	}
	defer func() {
		if resultErr != nil {
			file.Close()
			os.Remove(file.Name())
		}
	}()
	wire, plain := sha256.New(), sha256.New()
	encrypted, err := age.Encrypt(&spaceWriter{out: io.MultiWriter(file, wire), check: check}, s.recipients...)
	if err != nil {
		return obj, err
	}
	compressed, err := zstd.NewWriter(encrypted, zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(1<<20))
	if err != nil {
		return obj, err
	}
	writeErr := write(io.MultiWriter(compressed, plain))
	if err := errors.Join(writeErr, compressed.Close(), encrypted.Close(), ctx.Err()); err != nil {
		return obj, err
	}
	size, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		return obj, err
	}
	return stagedObject{file, size, hex.EncodeToString(wire.Sum(nil)), hex.EncodeToString(plain.Sum(nil))}, nil
}

func (o stagedObject) remove() {
	_ = o.Close()
	_ = os.Remove(o.Name())
}

func (o stagedObject) create(ctx context.Context, s settings, key string) error {
	err := o.put(ctx, s, key, http.Header{"If-None-Match": {"*"}})
	if errors.Is(err, backup.ErrObjectPrecondition) {
		// The service may have stored the object before the response was lost.
		existing, headErr := s.objects.Head(ctx, key)
		if headErr != nil {
			return headErr
		}
		if sealTerm(existing) == 0 && existing.Get(contentSHAHeader) == o.plainSHA {
			return nil
		}
	}
	return err
}

func (o stagedObject) put(ctx context.Context, s settings, key string, headers http.Header) error {
	headers.Set(contentSHAHeader, o.plainSHA)
	if _, err := o.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return s.objects.Put(ctx, key, headers, o.File, o.size, o.wireSHA)
}

func decryptObject(ctx context.Context, s settings, key string, read func(io.Reader) error) error {
	return readEncryptedObject(ctx, s, key, 0, read)
}

func readEncryptedObject(ctx context.Context, s settings, key string, expectedSeal uint64, read func(io.Reader) error) error {
	in, metadata, err := s.objects.Get(ctx, key)
	if err != nil {
		return err
	}
	defer in.Close()
	if sealTerm(metadata) != expectedSeal {
		return errSegmentSealed
	}
	src := &bodyReader{Context: ctx, r: in}
	encrypted, err := age.Decrypt(src, s.identity)
	if err != nil {
		if tErr := src.transportErr(); tErr != nil {
			return tErr
		}
		return errors.Join(errObjectEncoding, err)
	}
	compressed, err := zstd.NewReader(encrypted, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(32<<20))
	if err != nil {
		if tErr := src.transportErr(); tErr != nil {
			return tErr
		}
		return errors.Join(errObjectEncoding, err)
	}
	defer compressed.Close()
	if err := read(compressed); err != nil {
		if tErr := src.transportErr(); tErr != nil {
			return tErr
		}
		return err
	}
	// The callback must consume all decompressed bytes. Ensure the final age
	// chunk was also authenticated before making anything visible locally.
	if extra, err := io.Copy(io.Discard, encrypted); err != nil || extra != 0 {
		if tErr := src.transportErr(); tErr != nil {
			return tErr
		}
		return errors.Join(errObjectEncoding, err)
	}
	return nil
}

func writeSegmentHeader(out io.Writer, header segmentHeader) error {
	raw, err := json.Marshal(header)
	if err != nil {
		return err
	}
	if err := binary.Write(out, binary.BigEndian, uint32(len(raw))); err != nil {
		return err
	}
	_, err = out.Write(raw)
	return err
}

func readSegmentHeader(in io.Reader) (segmentHeader, error) {
	var size uint32
	var header segmentHeader
	if err := binary.Read(in, binary.BigEndian, &size); err != nil || size == 0 || size > 4096 {
		return header, errSegment
	}
	raw := make([]byte, size)
	if _, err := io.ReadFull(in, raw); err != nil || json.Unmarshal(raw, &header) != nil {
		return header, errSegment
	}
	return header, nil
}

var segmentName = regexp.MustCompile(`^seg/[0-9]{16}$`)

func validSegmentName(name string) bool { return segmentName.MatchString(name) }
