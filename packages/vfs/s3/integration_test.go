// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/packages/vfs"
	"github.com/sudosylabs/proctor/packages/vfs/s3"
	"github.com/sudosylabs/proctor/packages/vfs/vfstest"
)

var integrationSequence atomic.Uint64

func TestIntegrationConformance(t *testing.T) {
	endpoint := os.Getenv("VFS_S3_ENDPOINT")
	bucket := os.Getenv("VFS_S3_BUCKET")
	if endpoint == "" || bucket == "" {
		t.Skip("set VFS_S3_ENDPOINT and VFS_S3_BUCKET to run S3 conformance tests")
	}
	secure, err := strconv.ParseBool(defaultValue(os.Getenv("VFS_S3_SECURE"), "true"))
	require.NoError(t, err)
	ensureIntegrationBucket(t, endpoint, bucket, secure)

	newFS := func(t *testing.T, targetBucket string) vfs.FileSystem {
		t.Helper()
		prefix := fmt.Sprintf(
			"vfstest/%d/%d",
			time.Now().UnixNano(),
			integrationSequence.Add(1),
		)
		filesystem, err := s3.New(s3.Config{
			Endpoint:     endpoint,
			AccessKey:    os.Getenv("VFS_S3_ACCESS_KEY"),
			SecretKey:    os.Getenv("VFS_S3_SECRET_KEY"),
			SessionToken: os.Getenv("VFS_S3_SESSION_TOKEN"),
			Bucket:       targetBucket,
			Prefix:       prefix,
			Region:       os.Getenv("VFS_S3_REGION"),
			Secure:       secure,
		})
		require.NoError(t, err)
		if targetBucket == bucket {
			t.Cleanup(func() { cleanup(t, filesystem) })
		}
		return filesystem
	}
	vfstest.Run(t, func(t *testing.T) vfs.FileSystem { return newFS(t, bucket) })

	for _, size := range []int64{4096, 17 << 20} {
		t.Run(fmt.Sprintf("positioned-%d", size), func(t *testing.T) {
			filesystem := newFS(t, bucket)
			data := make([]byte, size+4)
			copy(data, "HEAD")
			copy(data[size:], "TAIL")
			reader := bytes.NewReader(data)
			_, err := reader.Seek(4, io.SeekStart)
			require.NoError(t, err)
			_, err = filesystem.Write(t.Context(), "positioned", reader, vfs.WriteOptions{Size: &size})
			require.NoError(t, err)
			file, err := filesystem.Open(t.Context(), "positioned", vfs.OpenOptions{})
			require.NoError(t, err)
			defer file.Body.Close()
			got, err := io.ReadAll(file.Body)
			require.NoError(t, err)
			require.True(t, bytes.Equal(got, data[4:]), "upload did not preserve the positioned bytes")
		})
	}

	t.Run("open consistent with stat", func(t *testing.T) {
		testOpenObjectVersion(t, newFS(t, bucket))
	})
	if os.Getenv("VFS_S3_CREATE_BUCKET") == "true" {
		t.Run("open a versioned object", func(t *testing.T) {
			client := integrationClient(t, endpoint, secure)
			versioned := "proctor-vfs-versioned-" + strconv.FormatInt(time.Now().UnixNano(), 10)
			require.NoError(t, client.MakeBucket(t.Context(), versioned,
				minio.MakeBucketOptions{Region: os.Getenv("VFS_S3_REGION")}))
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				for object := range client.ListObjects(ctx, versioned, minio.ListObjectsOptions{Recursive: true, WithVersions: true}) {
					if assert.NoError(t, object.Err) {
						assert.NoError(t, client.RemoveObject(ctx, versioned, object.Key,
							minio.RemoveObjectOptions{VersionID: object.VersionID}))
					}
				}
				assert.NoError(t, client.RemoveBucket(ctx, versioned))
			})
			require.NoError(t, client.EnableVersioning(t.Context(), versioned))
			testOpenObjectVersion(t, newFS(t, versioned))
		})
	}
}

func testOpenObjectVersion(t *testing.T, filesystem vfs.FileSystem) {
	t.Helper()
	ctx := t.Context()
	for _, tc := range []struct {
		name, want string
		options    vfs.OpenOptions
		replace    bool
	}{
		{name: "unchanged", want: "original"},
		{name: "replaced", want: "original", replace: true},
		{name: "unchanged range", want: "rig", options: vfs.OpenOptions{Offset: 1, Length: 3}},
		{name: "replaced range", options: vfs.OpenOptions{Offset: 1, Length: 3}, replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := strings.ReplaceAll(tc.name, " ", "-") + ".txt"
			original, err := filesystem.Write(ctx, name, strings.NewReader("original"), vfs.WriteOptions{})
			require.NoError(t, err)
			opened, err := filesystem.Open(ctx, name, tc.options)
			require.NoError(t, err)
			defer opened.Body.Close()
			require.Equal(t, original.Revision, opened.Info.Revision)
			require.EqualValues(t, len("original"), opened.Info.Size)
			if tc.replace {
				_, err = filesystem.Write(ctx, name, strings.NewReader("replacement"), vfs.WriteOptions{})
				require.NoError(t, err)
			}
			body, err := io.ReadAll(opened.Body)
			if tc.replace {
				require.ErrorIs(t, err, vfs.ErrConflict)
				require.Empty(t, body)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, string(body))
		})
	}
}

func ensureIntegrationBucket(t *testing.T, endpoint, bucket string, secure bool) {
	t.Helper()
	if os.Getenv("VFS_S3_CREATE_BUCKET") != "true" {
		return
	}
	client := integrationClient(t, endpoint, secure)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	exists, err := client.BucketExists(ctx, bucket)
	require.NoError(t, err)
	if !exists {
		require.NoError(t, client.MakeBucket(ctx, bucket, minio.MakeBucketOptions{Region: os.Getenv("VFS_S3_REGION")}))
	}
}

func integrationClient(t *testing.T, endpoint string, secure bool) *minio.Client {
	t.Helper()
	client, err := minio.New(endpoint, &minio.Options{
		Creds: credentials.NewStaticV4(
			os.Getenv("VFS_S3_ACCESS_KEY"), os.Getenv("VFS_S3_SECRET_KEY"), os.Getenv("VFS_S3_SESSION_TOKEN"),
		),
		Secure: secure,
		Region: os.Getenv("VFS_S3_REGION"),
	})
	require.NoError(t, err)
	return client
}

func cleanup(t *testing.T, filesystem vfs.FileSystem) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cursor := ""
	for {
		page, err := filesystem.List(ctx, vfs.ListOptions{Cursor: cursor})
		if !assert.NoError(t, err) {
			return
		}
		for _, entry := range page.Entries {
			if entry.IsDir {
				continue
			}
			assert.NoError(t, filesystem.Remove(ctx, entry.Path, vfs.RemoveOptions{}), "remove S3 test object %q", entry.Path)
		}
		if page.NextCursor == "" {
			return
		}
		cursor = page.NextCursor
	}
}

func defaultValue(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
