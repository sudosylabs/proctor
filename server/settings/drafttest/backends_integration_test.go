//go:build integration

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
)

func TestRedisDraftAuthenticatesAndSelectsDatabase(t *testing.T) {
	cfg := config.Default()
	cfg.Cache.Backend = "redis"
	address := os.Getenv("PROCTOR_TEST_REDIS_ADDRESS")
	require.NotEmpty(t, address)
	cfg.Cache.Redis.Addresses = []string{address}
	cfg.Cache.Redis.Database = 1
	require.True(t, Redis(t.Context(), cfg)[1].Passed)
	cfg.Cache.Redis.Database = 999
	require.False(t, Redis(t.Context(), cfg)[1].Passed)
	cfg.Cache.Redis.Database = 1
	cfg.Cache.Redis.Username = "missing"
	cfg.Cache.Redis.Password = "invalid"
	require.False(t, Redis(t.Context(), cfg)[1].Passed)
}

func TestS3DraftWritesReadsAndDeletesUnderPrefix(t *testing.T) {
	endpoint := os.Getenv("PROCTOR_TEST_S3_ENDPOINT")
	require.NotEmpty(t, endpoint)
	cfg := config.Default()
	cfg.VFS.Backend = "s3"
	cfg.VFS.S3 = config.VFSS3{Endpoint: endpoint, AccessKey: "proctorminio", SecretKey: "proctorminio-secret", Bucket: "settings-" + model.NewID(), Prefix: "draft", Region: "us-east-1"}
	s := cfg.VFS.S3
	client, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(s.AccessKey, s.SecretKey, ""), Region: s.Region})
	require.NoError(t, err)
	require.NoError(t, client.MakeBucket(t.Context(), s.Bucket, minio.MakeBucketOptions{Region: s.Region}))
	t.Cleanup(func() { require.NoError(t, client.RemoveBucket(context.Background(), s.Bucket)) })
	require.True(t, FileStorage(t.Context(), cfg)[0].Passed)
	for item := range client.ListObjects(t.Context(), s.Bucket, minio.ListObjectsOptions{Recursive: true}) {
		require.NoError(t, item.Err)
		t.Fatal("probe object was left behind")
	}
	cfg.VFS.S3.SecretKey = "wrong"
	require.False(t, FileStorage(t.Context(), cfg)[0].Passed)
}

func TestS3DraftCleansUpAfterLostPutResponse(t *testing.T) {
	endpoint := os.Getenv("PROCTOR_TEST_S3_ENDPOINT")
	require.NotEmpty(t, endpoint)
	upstream, err := url.Parse("http://" + endpoint)
	require.NoError(t, err)
	proxy := httputil.NewSingleHostReverseProxy(upstream) //nolint:gosec // G704: forwards only to the test's own S3 endpoint.
	var stored atomic.Bool
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.Request.Method == http.MethodPut && resp.StatusCode == http.StatusOK {
			stored.Store(true)
			_ = resp.Body.Close()
			resp.Body = io.NopCloser(strings.NewReader(""))
			resp.ContentLength = 0
			resp.Header.Del("Content-Length")
			resp.Header.Del("X-Amz-Version-Id")
			resp.StatusCode = http.StatusServiceUnavailable
		}
		return nil
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	s := config.VFSS3{Endpoint: strings.TrimPrefix(server.URL, "http://"), AccessKey: "proctorminio", SecretKey: "proctorminio-secret", Bucket: "settings-" + model.NewID(), Prefix: "draft", Region: "us-east-1"}
	client, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(s.AccessKey, s.SecretKey, ""), Region: s.Region})
	require.NoError(t, err)
	require.NoError(t, client.MakeBucket(t.Context(), s.Bucket, minio.MakeBucketOptions{Region: s.Region}))
	t.Cleanup(func() {
		ctx := context.Background()
		for o := range client.ListObjects(ctx, s.Bucket, minio.ListObjectsOptions{Recursive: true, WithVersions: true}) {
			require.NoError(t, o.Err)
			require.NoError(t, client.RemoveObject(ctx, s.Bucket, o.Key, minio.RemoveObjectOptions{VersionID: o.VersionID}))
		}
		require.NoError(t, client.RemoveBucket(ctx, s.Bucket))
	})
	require.NoError(t, client.EnableVersioning(t.Context(), s.Bucket))
	require.False(t, probeS3(t.Context(), s))
	require.True(t, stored.Load(), "the backing store accepted the PUT")
	for o := range client.ListObjects(t.Context(), s.Bucket, minio.ListObjectsOptions{Recursive: true, WithVersions: true}) {
		require.NoError(t, o.Err)
		t.Fatal("the failed probe left an object version behind")
	}
}
