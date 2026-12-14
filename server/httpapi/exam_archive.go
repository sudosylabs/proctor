// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
)

// archiveMember is one entry of a ZIP download. A directory's name ends in
// "/" and it has nothing to open.
type archiveMember struct {
	name     string
	size     int64
	modified time.Time
	open     func(context.Context) (io.ReadCloser, error)
}

// zipDownload sends members as a ZIP built while it streams, so nothing is
// buffered and the length is unknown up front. Files are stored, not
// compressed: most resources already are, and the server's CPU stays free.
// A file that fails to open or comes up short aborts the response rather than
// ending a ZIP that silently lacks it.
func zipDownload(ctx context.Context, filename string, members []archiveMember) route.ProtocolResult {
	// Headers and a directory record cost well under 256 bytes plus the name
	// twice; the bound only sizes the write deadline.
	bound := int64(1024)
	for _, member := range members {
		bound += member.size + 256 + 2*int64(len(member.name))
	}

	reader, writer := io.Pipe()
	go func() { writer.CloseWithError(writeZip(ctx, writer, members)) }()

	return route.StreamDownload(reader, bound).WithHeaders(http.Header{
		"Content-Type":        {"application/zip"},
		"Cache-Control":       {"private, no-store"},
		"Content-Disposition": {`attachment; filename="` + filename + `"`},
	})
}

func writeZip(ctx context.Context, destination io.Writer, members []archiveMember) error {
	archive := zip.NewWriter(destination)
	for _, member := range members {
		target, err := archive.CreateHeader(&zip.FileHeader{Name: member.name, Method: zip.Store, Modified: member.modified})
		if err != nil {
			return fmt.Errorf("add archive member: %w", err)
		}
		if member.open == nil {
			continue
		}

		body, err := member.open(ctx)
		if err != nil {
			return fmt.Errorf("open archive member: %w", err)
		}
		written, err := io.Copy(target, io.LimitReader(body, member.size+1))
		closeErr := body.Close()
		if err != nil {
			return fmt.Errorf("copy archive member: %w", err)
		}
		if written != member.size {
			return fmt.Errorf("archive member holds %d bytes, not the %d listed", written, member.size)
		}
		if closeErr != nil {
			return fmt.Errorf("close archive member: %w", closeErr)
		}
	}
	return archive.Close()
}

// resourceArchiveName names a resource inside the archive. Display names
// repeat and may hold any text, so the position leads, path separators and
// control characters become spaces, and the media type supplies a missing
// extension.
func resourceArchiveName(position int, displayName string, mediaType model.ExamResourceMediaType) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, displayName)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if len(cleaned) > 120 {
		cleaned = strings.ToValidUTF8(cleaned[:120], "")
	}

	name := fmt.Sprintf("%02d %s", position+1, cleaned)
	if extension := resourceExtension(mediaType); extension != "" && !strings.HasSuffix(strings.ToLower(name), extension) {
		name += extension
	}
	return name
}

func resourceExtension(mediaType model.ExamResourceMediaType) string {
	switch mediaType {
	case model.ExamResourceMediaPDF:
		return ".pdf"
	case model.ExamResourceMediaPNG:
		return ".png"
	case model.ExamResourceMediaJPEG:
		return ".jpg"
	case model.ExamResourceMediaWebP:
		return ".webp"
	case model.ExamResourceMediaText:
		return ".txt"
	case model.ExamResourceMediaMarkdown:
		return ".md"
	case model.ExamResourceMediaCSV:
		return ".csv"
	case model.ExamResourceMediaJSON:
		return ".json"
	default:
		return ""
	}
}

func starterArchiveName(path string, kind model.StarterWorkspaceEntryKind) string {
	if kind == model.StarterWorkspaceEntryDirectory {
		return path + "/"
	}
	return path
}
