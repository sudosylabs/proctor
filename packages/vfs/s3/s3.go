// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package s3 provides a VFS backend for Amazon S3 and compatible object
// storage services.
//
// S3 does not provide atomic rename. Move is implemented as server-side copy
// followed by removal of the source, and a failed removal may leave both
// objects present. Revision-protected moves and conditional destination writes
// are rejected rather than emulated with a racy stat-then-mutate sequence.
package s3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/sudosylabs/proctor/packages/vfs"
)

// Config configures an S3-compatible backend. Prefix is optional and scopes
// every VFS path to a key prefix inside Bucket.
type Config struct {
	Endpoint     string
	AccessKey    string
	SecretKey    string
	SessionToken string
	Bucket       string
	Prefix       string
	Region       string
	Secure       bool
}

// FS stores files in one S3 bucket.
type FS struct {
	client *minio.Client
	bucket string
	prefix string
}

// New creates an S3-compatible filesystem without performing network I/O.
// The bucket must already exist.
func New(config Config) (*FS, error) {
	if config.Endpoint == "" {
		return nil, vfs.Error("new", "", fmt.Errorf("endpoint is required"))
	}
	client, err := minio.New(config.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(config.AccessKey, config.SecretKey, config.SessionToken),
		Secure: config.Secure,
		Region: config.Region,
	})
	if err != nil {
		return nil, vfs.Error("new", "", err)
	}
	return NewWithClient(client, config.Bucket, config.Prefix)
}

// NewWithClient creates a filesystem from an existing MinIO client.
func NewWithClient(client *minio.Client, bucket, prefix string) (*FS, error) {
	if client == nil {
		return nil, vfs.Error("new", "", fmt.Errorf("client is nil"))
	}
	if bucket == "" {
		return nil, vfs.Error("new", "", fmt.Errorf("bucket is required"))
	}
	normalizedPrefix, err := normalizeStoragePrefix(prefix)
	if err != nil {
		return nil, vfs.Error("new", prefix, err)
	}
	return &FS{client: client, bucket: bucket, prefix: normalizedPrefix}, nil
}

func (f *FS) Capabilities() vfs.Capabilities {
	return vfs.Capabilities{
		AtomicMove:       false,
		ConditionalWrite: false,
		RangeRead:        true,
	}
}

// CheckRoot checks that the bucket exists with one HeadBucket request. The
// key prefix needs no check: object stores have no directories to create.
func (f *FS) CheckRoot(ctx context.Context) error {
	const op = "check root"
	if err := ctx.Err(); err != nil {
		return vfs.Error(op, "", err)
	}
	exists, err := f.client.BucketExists(ctx, f.bucket)
	if err != nil {
		return vfs.Error(op, "", translateError(err))
	}
	if !exists {
		return vfs.Error(op, "", fmt.Errorf("%w: bucket %q does not exist", vfs.ErrNotFound, f.bucket))
	}
	return nil
}

func (f *FS) Open(ctx context.Context, name string, options vfs.OpenOptions) (*vfs.File, error) {
	const op = "open"
	name, err := vfs.NormalizePath(name)
	if err != nil {
		return nil, vfs.Error(op, name, err)
	}
	if validateErr := options.Validate(); validateErr != nil {
		return nil, vfs.Error(op, name, validateErr)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, vfs.Error(op, name, ctxErr)
	}

	info, err := f.client.StatObject(ctx, f.bucket, f.key(name), minio.StatObjectOptions{})
	if err != nil {
		return nil, vfs.Error(op, name, translateError(err))
	}
	if options.Offset > info.Size {
		return nil, vfs.Error(op, name, vfs.ErrInvalidRange)
	}
	if options.Offset == info.Size {
		return &vfs.File{Info: objectInfo(name, info), Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	getOptions := minio.GetObjectOptions{}
	if err = getOptions.SetMatchETag(info.ETag); err != nil {
		return nil, vfs.Error(op, name, translateError(err))
	}
	if options.Offset > 0 || options.Length > 0 {
		end := int64(0)
		if options.Length > 0 {
			end = options.Offset + min(options.Length, info.Size-options.Offset) - 1
		}
		if setRangeErr := getOptions.SetRange(options.Offset, end); setRangeErr != nil {
			return nil, vfs.Error(op, name, vfs.ErrInvalidRange)
		}
	}
	object, err := f.client.GetObject(ctx, f.bucket, f.key(name), getOptions)
	if err != nil {
		return nil, vfs.Error(op, name, translateError(err))
	}
	var body io.ReadCloser = object
	if options.Length > 0 {
		body = &limitedReadCloser{Reader: io.LimitReader(object, options.Length), closer: object}
	}
	return &vfs.File{Info: objectInfo(name, info), Body: &objectReadCloser{ReadCloser: body, path: name}}, nil
}

func (f *FS) Write(ctx context.Context, name string, body io.Reader, options vfs.WriteOptions) (vfs.Info, error) {
	const op = "write"
	name, err := vfs.NormalizePath(name)
	if err != nil {
		return vfs.Info{}, vfs.Error(op, name, err)
	}
	if body == nil {
		return vfs.Info{}, vfs.Error(op, name, fmt.Errorf("body is nil"))
	}
	if validateErr := options.Validate(); validateErr != nil {
		return vfs.Info{}, vfs.Error(op, name, validateErr)
	}
	if options.ExpectedRevision != "" || options.NoOverwrite {
		return vfs.Info{}, vfs.Error(op, name, vfs.ErrUnsupported)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return vfs.Info{}, vfs.Error(op, name, ctxErr)
	}

	size := int64(-1)
	if options.Size != nil {
		size = *options.Size
		body, err = exactUploadBody(body, size)
		if err != nil {
			return vfs.Info{}, vfs.Error(op, name, err)
		}
	}
	uploaded, err := f.client.PutObject(ctx, f.bucket, f.key(name), body, size, putObjectOptions(size))
	if err != nil {
		return vfs.Info{}, vfs.Error(op, name, translateError(err))
	}
	modifiedAt := uploaded.LastModified.UTC()
	if modifiedAt.IsZero() {
		modifiedAt = time.Now().UTC()
	}
	return vfs.Info{
		Path:       name,
		Size:       uploaded.Size,
		ModifiedAt: modifiedAt,
		Revision:   revision(uploaded.VersionID, uploaded.ETag),
	}, nil
}

// exactUploadBody preserves seekable uploads while checking their remaining
// length. For streams, withholding the last byte prevents publication until
// EOF has confirmed the declared size.
func exactUploadBody(body io.Reader, size int64) (io.Reader, error) {
	if seeker, ok := body.(io.Seeker); ok {
		start, err := seeker.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, err
		}
		end, endErr := seeker.Seek(0, io.SeekEnd)
		_, resetErr := seeker.Seek(start, io.SeekStart)
		if err := errors.Join(endErr, resetErr); err != nil {
			return nil, err
		}
		if end-start != size {
			return nil, fmt.Errorf("size mismatch: expected %d bytes, received %d", size, end-start)
		}
		// Multipart uploads issue ReadAt calls relative to the object.
		// Rebase the offset without buffering or exposing the skipped prefix.
		if at, ok := body.(io.ReaderAt); ok && start != 0 {
			return io.NewSectionReader(at, start, size), nil
		}
		return body, nil
	}
	if size == 0 {
		return bytes.NewReader(nil), requireUploadEOF(body)
	}
	return io.MultiReader(io.LimitReader(body, size-1), &uploadTail{source: body}), nil
}

type uploadTail struct {
	source io.Reader
	done   bool
}

func (r *uploadTail) Read(buffer []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	if len(buffer) == 0 {
		return 0, nil
	}
	if _, err := io.ReadFull(r.source, buffer[:1]); err != nil {
		return 0, fmt.Errorf("size mismatch reading the final upload byte: %w", err)
	}
	if err := requireUploadEOF(r.source); err != nil {
		return 0, err
	}
	r.done = true
	return 1, nil
}

func requireUploadEOF(body io.Reader) error {
	var extra [1]byte
	if _, err := io.ReadFull(body, extra[:]); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return errors.New("size mismatch: upload is longer than declared")
	}
	return nil
}

// unsizedPartSize is the multipart part size used when a write does not
// declare its size. MinIO otherwise sizes parts for a 5 TiB object and buffers
// one ~512 MiB part per upload in memory. With 16 MiB parts each unsized
// upload buffers at most one part, and an unsized object may reach
// 16 MiB * 10000 parts (about 156 GiB).
const unsizedPartSize = 16 << 20

func putObjectOptions(size int64) minio.PutObjectOptions {
	if size < 0 {
		return minio.PutObjectOptions{PartSize: unsizedPartSize}
	}
	return minio.PutObjectOptions{}
}

func (f *FS) Stat(ctx context.Context, name string) (vfs.Info, error) {
	const op = "stat"
	name, err := vfs.NormalizePath(name)
	if err != nil {
		return vfs.Info{}, vfs.Error(op, name, err)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return vfs.Info{}, vfs.Error(op, name, ctxErr)
	}
	info, err := f.client.StatObject(ctx, f.bucket, f.key(name), minio.StatObjectOptions{})
	if err != nil {
		return vfs.Info{}, vfs.Error(op, name, translateError(err))
	}
	return objectInfo(name, info), nil
}

func (f *FS) Remove(ctx context.Context, name string, options vfs.RemoveOptions) error {
	const op = "remove"
	name, err := vfs.NormalizePath(name)
	if err != nil {
		return vfs.Error(op, name, err)
	}
	if options.ExpectedRevision != "" {
		return vfs.Error(op, name, vfs.ErrUnsupported)
	}
	if err := ctx.Err(); err != nil {
		return vfs.Error(op, name, err)
	}
	if _, err := f.client.StatObject(ctx, f.bucket, f.key(name), minio.StatObjectOptions{}); err != nil {
		return vfs.Error(op, name, translateError(err))
	}
	if err := f.client.RemoveObject(ctx, f.bucket, f.key(name), minio.RemoveObjectOptions{}); err != nil {
		return vfs.Error(op, name, translateError(err))
	}
	return nil
}

func (f *FS) List(ctx context.Context, options vfs.ListOptions) (vfs.Page, error) {
	const op = "list"
	options, err := options.Normalize()
	if err != nil {
		return vfs.Page{}, vfs.Error(op, options.Prefix, err)
	}
	if err := ctx.Err(); err != nil {
		return vfs.Page{}, vfs.Error(op, options.Prefix, err)
	}

	listOptions := minio.ListObjectsOptions{
		Prefix:     f.keyPrefix(options.Prefix),
		Recursive:  options.Delimiter == "",
		MaxKeys:    options.Limit + 1,
		StartAfter: f.keyCursor(options.Cursor),
	}
	listContext, cancel := context.WithCancel(ctx)
	defer cancel()
	// minio-go yields each response page's objects before its common
	// prefixes, so a prefix can arrive after objects that sort after it. A
	// page holds at most MaxKeys entries; after reading twice that many, the
	// smallest MaxKeys entries read are the true first ones.
	wanted := 2 * listOptions.MaxKeys
	entries := make([]vfs.Info, 0, wanted)
	enough := false
	for info := range f.client.ListObjects(listContext, f.bucket, listOptions) {
		if info.Err != nil {
			if enough && errors.Is(info.Err, context.Canceled) {
				continue
			}
			return vfs.Page{}, vfs.Error(op, options.Prefix, translateError(info.Err))
		}
		if enough {
			continue
		}
		name, ok := f.name(info.Key)
		if !ok || name == "" {
			continue
		}
		entry := objectInfo(name, info)
		if strings.HasSuffix(info.Key, "/") {
			entry.IsDir = true
			entry.Size = 0
			entry.Revision = ""
		}
		entries = append(entries, entry)
		if len(entries) >= wanted {
			enough = true
			cancel()
		}
	}

	slices.SortFunc(entries, func(a, b vfs.Info) int { return strings.Compare(a.Path, b.Path) })
	entries = entries[:min(len(entries), options.Limit+1)]
	page := vfs.Page{Entries: entries}
	if len(page.Entries) > options.Limit {
		page.Entries = page.Entries[:options.Limit]
		page.NextCursor = page.Entries[len(page.Entries)-1].Path
	}
	return page, nil
}

func (f *FS) Copy(ctx context.Context, source, destination string, options vfs.TransferOptions) (vfs.Info, error) {
	const op = "copy"
	source, destination, err := normalizeTransfer(source, destination, options)
	if err != nil {
		return vfs.Info{}, vfs.Error(op, source+" -> "+destination, err)
	}
	if options.NoOverwrite || options.DestinationRevision != "" {
		return vfs.Info{}, vfs.Error(op, destination, vfs.ErrUnsupported)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return vfs.Info{}, vfs.Error(op, source+" -> "+destination, ctxErr)
	}

	sourceOptions := minio.CopySrcOptions{Bucket: f.bucket, Object: f.key(source)}
	if options.SourceRevision != "" {
		kind, value, ok := parseRevision(options.SourceRevision)
		if !ok {
			return vfs.Info{}, vfs.Error(op, source, vfs.ErrConflict)
		}
		if kind == "version" {
			sourceOptions.VersionID = value
		} else {
			sourceOptions.MatchETag = value
		}
	}
	uploaded, err := f.client.CopyObject(ctx,
		minio.CopyDestOptions{Bucket: f.bucket, Object: f.key(destination)},
		sourceOptions,
	)
	if err != nil {
		return vfs.Info{}, vfs.Error(op, source+" -> "+destination, translateError(err))
	}
	// CopyObject does not return the object's size. Read the current
	// destination with the copied ETag and check its version as well.
	statOptions := minio.StatObjectOptions{}
	if err = statOptions.SetMatchETag(uploaded.ETag); err != nil {
		return vfs.Info{}, vfs.Error(op, destination, translateError(err))
	}
	info, err := f.client.StatObject(ctx, f.bucket, f.key(destination), statOptions)
	if err != nil {
		return vfs.Info{}, vfs.Error(op, destination, translateError(err))
	}
	if revision(info.VersionID, info.ETag) != revision(uploaded.VersionID, uploaded.ETag) {
		return vfs.Info{}, vfs.Error(op, destination, vfs.ErrConflict)
	}
	return objectInfo(destination, info), nil
}

func (f *FS) Move(ctx context.Context, source, destination string, options vfs.TransferOptions) (vfs.Info, error) {
	source, destination, err := normalizeTransfer(source, destination, options)
	if err != nil {
		return vfs.Info{}, vfs.Error("move", source+" -> "+destination, err)
	}
	// The client cannot condition deletion on the current source revision.
	// Reject before copying so an unsupported move changes neither path.
	if options.SourceRevision != "" {
		return vfs.Info{}, vfs.Error("move", source, vfs.ErrUnsupported)
	}
	info, err := f.Copy(ctx, source, destination, options)
	if err != nil {
		return vfs.Info{}, err
	}
	if err := f.Remove(ctx, source, vfs.RemoveOptions{}); err != nil {
		return vfs.Info{}, vfs.Error("move", source+" -> "+destination, err)
	}
	return info, nil
}

func (f *FS) key(name string) string {
	return f.prefix + name
}

func (f *FS) keyPrefix(prefix string) string {
	return f.prefix + prefix
}

func (f *FS) keyCursor(cursor string) string {
	if cursor == "" {
		return ""
	}
	return f.prefix + cursor
}

func (f *FS) name(key string) (string, bool) {
	if !strings.HasPrefix(key, f.prefix) {
		return "", false
	}
	return strings.TrimPrefix(key, f.prefix), true
}

func normalizeStoragePrefix(prefix string) (string, error) {
	prefix = strings.TrimPrefix(prefix, "/")
	if prefix == "" {
		return "", nil
	}
	normalized, err := vfs.NormalizePrefix(prefix)
	if err != nil {
		return "", err
	}
	if !strings.HasSuffix(normalized, "/") {
		normalized += "/"
	}
	return normalized, nil
}

func objectInfo(name string, info minio.ObjectInfo) vfs.Info {
	return vfs.Info{
		Path:       name,
		Size:       info.Size,
		ModifiedAt: info.LastModified.UTC(),
		Revision:   revision(info.VersionID, info.ETag),
	}
}

func revision(versionID, etag string) string {
	if versionID != "" {
		return "version:" + versionID
	}
	if etag != "" {
		return "etag:" + strings.Trim(etag, `"`)
	}
	return ""
}

func parseRevision(value string) (kind, revisionValue string, ok bool) {
	kind, revisionValue, ok = strings.Cut(value, ":")
	if !ok || revisionValue == "" || (kind != "version" && kind != "etag") {
		return "", "", false
	}
	return kind, revisionValue, true
}

func normalizeTransfer(source, destination string, options vfs.TransferOptions) (string, string, error) {
	source, err := vfs.NormalizePath(source)
	if err != nil {
		return source, destination, err
	}
	destination, err = vfs.NormalizePath(destination)
	if err != nil {
		return source, destination, err
	}
	if source == destination {
		return source, destination, fmt.Errorf("%w: source and destination are equal", vfs.ErrConflict)
	}
	if err := options.Validate(); err != nil {
		return source, destination, err
	}
	return source, destination, nil
}

type objectReadCloser struct {
	io.ReadCloser
	path string
}

func (r *objectReadCloser) Read(buffer []byte) (int, error) {
	n, err := r.ReadCloser.Read(buffer)
	if err != nil && err != io.EOF {
		return n, vfs.Error("open", r.path, translateError(err))
	}
	return n, err
}

type limitedReadCloser struct {
	io.Reader
	closer io.Closer
}

func (r *limitedReadCloser) Close() error {
	return r.closer.Close()
}

func translateError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	response := minio.ToErrorResponse(err)
	switch response.Code {
	case "NoSuchKey", "NoSuchObject", "NoSuchBucket", "NoSuchVersion", "NotFound":
		return errors.Join(vfs.ErrNotFound, err)
	case "PreconditionFailed", "ConditionalRequestConflict":
		return errors.Join(vfs.ErrConflict, err)
	case "InvalidRange", "RequestedRangeNotSatisfiable":
		return errors.Join(vfs.ErrInvalidRange, err)
	default:
		return err
	}
}
