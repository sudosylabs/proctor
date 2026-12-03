// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
)

// FileStorage exercises the proposed storage location on this node.
func FileStorage(ctx context.Context, cfg config.Config) []Check {
	switch cfg.VFS.Backend {
	case "local":
		f, err := os.CreateTemp(cfg.VFS.Local.Root, ".proctor-settings-*")
		if err != nil {
			return []Check{{Code: "settings.check.local_directory"}}
		}
		_, writeErr := f.Write([]byte("probe"))
		closeErr := f.Close()
		removeErr := os.Remove(f.Name())
		return []Check{{Code: "settings.check.local_directory", Passed: errors.Join(writeErr, closeErr, removeErr) == nil}}
	case "s3":
		return []Check{{Code: "settings.check.s3_object", Passed: probeS3(ctx, cfg.VFS.S3)}}
	default:
		return Validation(ctx, cfg)
	}
}

type probeTransport struct {
	target *url.URL
	base   *http.Transport
}

func (t probeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != t.target.Host || req.URL.Scheme != t.target.Scheme {
		return nil, errors.New("unexpected object store destination")
	}
	resp, err := t.base.RoundTrip(req)
	if err == nil && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		_ = resp.Body.Close()
		return nil, errors.New("object store redirected the test")
	}
	return resp, err
}

func probeS3(ctx context.Context, cfg config.VFSS3) bool {
	scheme, port := "http", "80"
	if cfg.Secure {
		scheme, port = "https", "443"
	}
	endpoint, err := url.Parse(scheme + "://" + cfg.Endpoint)
	if err != nil || endpoint.Hostname() == "" {
		return false
	}
	if endpoint.Port() != "" {
		port = endpoint.Port()
	}
	checked, err := Resolve(ctx, net.JoinHostPort(endpoint.Hostname(), port))
	if err != nil {
		return false
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: endpoint.Hostname()},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			for _, addr := range checked {
				if conn, dialErr := d.DialContext(ctx, network, addr); dialErr == nil {
					return conn, nil
				}
			}
			return nil, errors.New("object store connection failed")
		}}
	defer transport.CloseIdleConnections()
	client, err := minio.New(cfg.Endpoint, &minio.Options{Secure: cfg.Secure, Region: cfg.Region, BucketLookup: minio.BucketLookupPath,
		Creds: credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, cfg.SessionToken), Transport: probeTransport{endpoint, transport}, MaxRetries: 1})
	if err != nil {
		return false
	}
	body := []byte(model.NewID())
	key := path.Join(cfg.Prefix, ".proctor-settings-"+model.NewID())
	// Reserve part of the overall deadline for deleting the unique object.
	work := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		work, cancel = context.WithDeadline(ctx, deadline.Add(-time.Second))
		defer cancel()
	}
	opts := minio.PutObjectOptions{DisableMultipart: true}
	opts.SetMatchETagExcept("*")
	info, err := client.PutObject(work, cfg.Bucket, key, bytes.NewReader(body), int64(len(body)), opts)
	verified := false
	if err == nil {
		object, getErr := client.GetObject(work, cfg.Bucket, key, minio.GetObjectOptions{VersionID: info.VersionID})
		if getErr == nil {
			data, readErr := io.ReadAll(io.LimitReader(object, int64(len(body)+1)))
			closeErr := object.Close()
			verified = readErr == nil && closeErr == nil && bytes.Equal(data, body)
		}
	} else {
		// If the conditional put collided, the object belongs to someone else.
		if minio.ToErrorResponse(err).Code == "PreconditionFailed" {
			return false
		}
		// The store may have committed the PUT before the response was lost.
		// Recover its version so cleanup also works in a versioned bucket.
		if stored, statErr := client.StatObject(ctx, cfg.Bucket, key, minio.StatObjectOptions{}); statErr == nil {
			info.VersionID = stored.VersionID
		}
	}
	deleteErr := client.RemoveObject(ctx, cfg.Bucket, key, minio.RemoveObjectOptions{VersionID: info.VersionID})
	return verified && deleteErr == nil
}
