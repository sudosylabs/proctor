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
	"os"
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
