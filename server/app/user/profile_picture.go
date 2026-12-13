// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package user

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

const maximumProfilePictureBytes int64 = 5 << 20

// ErrInvalidProfilePicture is returned by the image normalizer for input that
// is not an acceptable image; the service maps it to profile_picture.invalid.
var ErrInvalidProfilePicture = errors.New("invalid profile picture")

// PictureFiles is the port to profile-picture bytes, which live outside the
// application.
type PictureFiles interface {
	NormalizeAndStoreProfilePicture(context.Context, model.FileRevisionID, io.Reader, int64, time.Time) ([]model.FileRendition, error)
	RemoveProfilePictureRenditions(context.Context, model.FileRevisionID, []model.FileRendition) error
	OpenProfilePictureRendition(context.Context, model.FileRevisionID, model.FileRenditionID) (io.ReadCloser, error)
}

type UploadProfilePictureCommand struct {
	UserID           model.UserID
	ExpectedRevision int64
	ExpectedSHA256   string
	Body             io.Reader
	Size             int64
}

type GetProfilePictureQuery struct {
	UserID model.UserID
	Size   int
}
type RemoveProfilePictureCommand struct {
	UserID         model.UserID
	ExpectedSHA256 string
}

// ProfilePictureContent is a profile picture to serve. ETag is the quoted
// SHA-256 of the bytes; the caller owns Body and must close it.
type ProfilePictureContent struct {
	Body      io.ReadCloser
	MediaType string
	Size      int64
	ETag      string
}

// UploadProfilePicture stores the renditions before publishing, so the
// picture and its audit event commit together.
func (s *Service) UploadProfilePicture(
	ctx context.Context,
	inv invocation.Invocation,
	command UploadProfilePictureCommand,
) (*model.User, error) {
	userID := command.UserID
	if !userID.IsValid() ||
		command.ExpectedRevision < 0 ||
		command.Body == nil ||
		command.Size == 0 ||
		command.Size < -1 ||
		command.Size > maximumProfilePictureBytes {
		return nil, apperror.New("request.invalid").WithField("field", "profile_picture")
	}

	if err := s.authorizer.AuthorizeProfilePictureWrite(ctx, inv, userID); err != nil {
		return nil, err
	}

	current, err := s.users.Get(ctx, userID)
	if err != nil {
		return nil, StoreErrors.Translate(err)
	}
	if command.ExpectedRevision > 0 && current.Revision != command.ExpectedRevision {
		return nil, apperror.New("user.conflict").WithField("resource", "user")
	}

	currentState, err := s.checkProfilePicturePrecondition(ctx, command, current)
	if err != nil {
		return nil, err
	}

	at := model.TimeUTC(s.now())
	staged, err := s.stageProfilePictureUpload(ctx, inv, current, at)
	if err != nil {
		return nil, err
	}

	renditions, err := s.pictures.NormalizeAndStoreProfilePicture(ctx, staged.revision.ID, command.Body, command.Size, at)
	if err != nil {
		return nil, profilePictureNormalizationError(err)
	}

	if currentState != nil && sameNormalizedProfilePicture(currentState, renditions) {
		if err = s.pictures.RemoveProfilePictureRenditions(ctx, staged.revision.ID, renditions); err != nil {
			return nil, apperror.New("profile_picture.unavailable").Wrap(err)
		}

		err = s.files.DiscardProfilePictureUpload(ctx, &store.ProfilePictureUploadDiscard{
			ActorID:                   inv.Principal().UserID,
			UserID:                    current.ID,
			ExpectedUserRevision:      current.Revision,
			ExpectedActiveEntryID:     currentState.EntryID,
			ExpectedCurrentRevisionID: currentState.RevisionID,
			UploadEntryID:             staged.entryID,
			RevisionID:                staged.revision.ID,
			LeaseID:                   staged.lease.ID,
		})
		if err != nil {
			return nil, profilePictureStoreErrors.Translate(err)
		}

		return current, nil
	}

	return s.publishProfilePicture(ctx, inv, current, staged, renditions, at)
}

type stagedProfilePictureUpload struct {
	entryID  model.FileEntryID
	revision *model.FileRevision
	lease    *model.UploadLease
}

// checkProfilePicturePrecondition returns the custom picture being replaced,
// or nil when the user shows their default. If-Match names what the caller
// saw: it is required over a custom picture and, when sent over the default,
// must name the default the caller was served.
func (s *Service) checkProfilePicturePrecondition(
	ctx context.Context,
	command UploadProfilePictureCommand,
	current *model.User,
) (*store.ProfilePictureState, error) {
	expected := strings.TrimSpace(command.ExpectedSHA256)
	if current.CustomProfilePictureFileID.IsZero() {
		if expected == "" {
			return nil, nil
		}
		_, digest, err := defaultProfilePicture(current.DefaultProfilePictureSeed)
		if err != nil {
			return nil, err
		}
		if expected != digest {
			return nil, apperror.New("user.conflict").WithField("resource", "profile_picture")
		}
		return nil, nil
	}

	if expected == "" {
		return nil, apperror.New("request.invalid").WithField("field", "if_match")
	}
	state, err := s.getProfilePictureState(ctx, current.ID)
	if err != nil {
		return nil, profilePictureStoreErrors.Translate(err)
	}
	if state.EntryID != current.CustomProfilePictureFileID || !profilePictureChecksumMatches(state, expected) {
		return nil, apperror.New("user.conflict").WithField("resource", "profile_picture")
	}
	return state, nil
}

func (s *Service) stageProfilePictureUpload(
	ctx context.Context,
	inv invocation.Invocation,
	current *model.User,
	at time.Time,
) (stagedProfilePictureUpload, error) {
	entryID := current.CustomProfilePictureFileID
	var entry *model.FileEntry
	var err error
	if entryID.IsZero() {
		entry, err = model.NewFileEntry(model.NewFileEntryID(), model.FileIndexingNone, at)
		if err != nil {
			return stagedProfilePictureUpload{}, profilePictureStoreErrors.Translate(err)
		}

		entryID = entry.ID
	}

	revision, err := model.NewFileRevision(
		model.NewFileRevisionID(),
		entryID,
		model.FileAvailabilityPending,
		model.FileIndexingNotRequired,
		at,
	)
	if err != nil {
		return stagedProfilePictureUpload{}, profilePictureStoreErrors.Translate(err)
	}

	lease, err := model.NewUploadLease(model.NewUploadLeaseID(), revision.ID, inv.Principal().UserID, at, at.Add(time.Hour))
	if err != nil {
		return stagedProfilePictureUpload{}, profilePictureStoreErrors.Translate(err)
	}

	if entry != nil {
		_, err = s.files.CreateUpload(ctx, &store.FileUploadCreation{Entry: entry, Revision: revision, Lease: lease})
	} else {
		_, err = s.files.CreateRevisionUpload(ctx, &store.FileRevisionUploadCreation{EntryID: entryID, Revision: revision, Lease: lease})
	}

	if err != nil {
		return stagedProfilePictureUpload{}, profilePictureStoreErrors.Translate(err)
	}

	return stagedProfilePictureUpload{entryID: entryID, revision: revision, lease: lease}, nil
}

func profilePictureNormalizationError(err error) error {
	var capacity apperror.WorkCapacityExceeded
	if errors.As(err, &capacity) {
		return apperror.New("service.busy").Wrap(err)
	}
	if errors.Is(err, ErrInvalidProfilePicture) {
		return apperror.New("profile_picture.invalid").Wrap(err)
	}
	return apperror.New("profile_picture.unavailable").Wrap(err)
}

func (s *Service) publishProfilePicture(
	ctx context.Context,
	inv invocation.Invocation,
	current *model.User,
	staged stagedProfilePictureUpload,
	renditions []model.FileRendition,
	at time.Time,
) (*model.User, error) {
	entryID := staged.entryID
	changedAt := model.TimeUTC(s.now())
	if changedAt.Before(at) {
		changedAt = at
	}

	action := model.ActionUserManage
	if inv.Principal().UserID == current.ID {
		action = model.ActionUserProfilePictureManage
	}

	published, err := access.RunAudited(
		ctx,
		s.auditor,
		access.Mutation{
			Invocation: inv,
			Action:     action,
			Resource:   model.Resource{Type: model.ResourceUser, ID: current.ID.String()},
			Operation:  "set_profile_picture",
			Value:      map[string]any{"user_id": current.ID.String(), "active_file_entry_id": entryID.String()},
			Prior:      map[string]any{"user": current.Auditable(), "active_file_entry_id": current.CustomProfilePictureFileID.String()},
			At:         changedAt,
		},
		func(ctx context.Context, reference access.MutationReference) (*store.ProfilePicturePublicationResult, error) {
			return s.files.PublishProfilePicture(ctx, &store.ProfilePicturePublication{
				ActorID:              inv.Principal().UserID,
				UserID:               current.ID,
				ExpectedUserRevision: current.Revision,
				EntryID:              entryID,
				RevisionID:           staged.revision.ID,
				LeaseID:              staged.lease.ID,
				Renditions:           renditions,
				ChangedAt:            changedAt,
				AuditEventID:         reference.ID,
				AuditAt:              reference.MutationAt,
			})
		},
		profilePictureStoreErrors.Translate,
	)
	if err != nil {
		// The commit may have succeeded with its acknowledgement lost, so leave the
		// staged bytes to reconciliation and lease cleanup.
		return nil, err
	}

	if err := s.publishProfilePictureChanged(ctx, published.User); err != nil {
		s.publisher.Report(ctx, "user_profile_picture_changed", err)
	}

	return published.User, nil
}

func profilePictureChecksumMatches(state *store.ProfilePictureState, expected string) bool {
	if state == nil {
		return false
	}
	expected = strings.TrimSpace(expected)
	for _, rendition := range state.Renditions {
		if rendition.SHA256 == expected {
			return true
		}
	}
	return false
}

func sameNormalizedProfilePicture(state *store.ProfilePictureState, renditions []model.FileRendition) bool {
	if state == nil || len(state.Renditions) != len(renditions) {
		return false
	}

	currentByName := make(map[string]model.FileRendition, len(state.Renditions))
	for _, rendition := range state.Renditions {
		if _, duplicate := currentByName[rendition.Name]; duplicate {
			return false
		}

		currentByName[rendition.Name] = rendition
	}

	for _, rendition := range renditions {
		current, found := currentByName[rendition.Name]
		if !found ||
			current.MediaType != rendition.MediaType ||
			current.Size != rendition.Size ||
			current.Width != rendition.Width ||
			current.Height != rendition.Height ||
			current.SHA256 != rendition.SHA256 {
			return false
		}

		delete(currentByName, rendition.Name)
	}

	return len(currentByName) == 0
}

// RemoveProfilePicture reverts the user to their default picture.
func (s *Service) RemoveProfilePicture(
	ctx context.Context,
	inv invocation.Invocation,
	command RemoveProfilePictureCommand,
) (*model.User, error) {
	userID := command.UserID
	expectedSHA256 := strings.TrimSpace(command.ExpectedSHA256)
	if !userID.IsValid() || expectedSHA256 == "" {
		return nil, apperror.New("request.invalid").WithField("field", "if_match")
	}
	if err := s.authorizer.AuthorizeProfilePictureWrite(ctx, inv, userID); err != nil {
		return nil, err
	}

	current, err := s.users.Get(ctx, userID)
	if err != nil {
		return nil, StoreErrors.Translate(err)
	}
	if current.CustomProfilePictureFileID.IsZero() {
		return nil, apperror.New("user.conflict").WithField("resource", "profile_picture")
	}

	state, err := s.getProfilePictureState(ctx, current.ID)
	if err != nil {
		return nil, profilePictureStoreErrors.Translate(err)
	}
	if state.EntryID != current.CustomProfilePictureFileID || !profilePictureChecksumMatches(state, expectedSHA256) {
		return nil, apperror.New("user.conflict").WithField("resource", "profile_picture")
	}

	action := model.ActionUserManage
	if inv.Principal().UserID == current.ID {
		action = model.ActionUserProfilePictureManage
	}

	changedAt := model.TimeUTC(s.now())
	updated, err := access.RunAudited(
		ctx,
		s.auditor,
		access.Mutation{
			Invocation: inv,
			Action:     action,
			Resource:   model.Resource{Type: model.ResourceUser, ID: current.ID.String()},
			Operation:  "remove_profile_picture",
			Value:      map[string]any{"user_id": current.ID.String()},
			Prior:      map[string]any{"user": current.Auditable(), "active_file_entry_id": current.CustomProfilePictureFileID.String()},
			At:         changedAt,
		},
		func(ctx context.Context, reference access.MutationReference) (*model.User, error) {
			return s.files.RemoveProfilePicture(ctx, &store.ProfilePictureRemoval{
				ActorID:                   inv.Principal().UserID,
				UserID:                    current.ID,
				ExpectedUserRevision:      current.Revision,
				EntryID:                   state.EntryID,
				ExpectedCurrentRevisionID: state.RevisionID,
				ExpectedSHA256:            expectedSHA256,
				ChangedAt:                 changedAt,
				AuditEventID:              reference.ID,
				AuditAt:                   reference.MutationAt,
			})
		},
		profilePictureStoreErrors.Translate,
	)
	if err != nil {
		return nil, err
	}

	if err := s.publishProfilePictureChanged(ctx, updated); err != nil {
		s.publisher.Report(ctx, "user_profile_picture_changed", err)
	}

	return updated, nil
}

// GetProfilePicture serves the custom picture's rendition at Size, or the
// default drawn from the user's seed. The default is vector, so Size doesn't
// change it. Size must be 128, 256 or 512.
func (s *Service) GetProfilePicture(
	ctx context.Context,
	inv invocation.Invocation,
	query GetProfilePictureQuery,
) (*ProfilePictureContent, error) {
	return s.getProfilePicture(ctx, inv, query)
}

func (s *Service) getProfilePicture(
	ctx context.Context,
	inv invocation.Invocation,
	query GetProfilePictureQuery,
) (*ProfilePictureContent, error) {
	lookup := store.ProfilePictureRenditionLookup{UserID: query.UserID, Name: fmt.Sprintf("profile_%d", query.Size)}
	id := lookup.UserID
	if lookup.Validate() != nil || (query.Size != 128 && query.Size != 256 && query.Size != 512) {
		return nil, apperror.New("request.invalid")
	}
	if _, err := s.authorizer.AuthorizeProfileRead(ctx, inv, id); err != nil {
		return nil, err
	}

	user, err := s.users.Get(ctx, id)
	if err != nil {
		return nil, StoreErrors.Translate(err)
	}

	if user.CustomProfilePictureFileID.IsZero() {
		picture, digest, drawErr := defaultProfilePicture(user.DefaultProfilePictureSeed)
		if drawErr != nil {
			return nil, drawErr
		}
		return &ProfilePictureContent{
			Body:      io.NopCloser(bytes.NewReader(picture)),
			MediaType: "image/svg+xml",
			Size:      int64(len(picture)),
			ETag:      `"` + digest + `"`,
		}, nil
	}

	rendition, err := s.files.GetProfilePictureRendition(ctx, id, lookup.Name)
	if err != nil {
		return nil, profilePictureStoreErrors.Translate(err)
	}

	body, err := s.pictures.OpenProfilePictureRendition(ctx, rendition.RevisionID, rendition.ID)
	if err != nil {
		return nil, apperror.New("profile_picture.unavailable").Wrap(errors.Join(errUnreadablePicture, err))
	}

	return &ProfilePictureContent{Body: body, MediaType: rendition.MediaType, Size: rendition.Size, ETag: `"` + rendition.SHA256 + `"`}, nil
}

// errUnreadablePicture marks a stored picture whose content can't be opened.
var errUnreadablePicture = errors.New("profile picture content can't be read")

// MaxProfilePictureBatch bounds the authorized directory picture read.
const MaxProfilePictureBatch = 50

const (
	profilePictureBatchWorkers = 8
	maxDirectoryPictureBytes   = 128 << 10
)

// DirectoryProfilePicture is one authorized picture in a directory batch: the
// custom JPEG rendition, or the default SVG drawn from the User's seed.
type DirectoryProfilePicture struct {
	UserID    model.UserID
	MediaType string
	Content   []byte
}

// ListProfilePictures reads the 256-pixel pictures for one directory page,
// custom or default. A missing or hidden User is left out, and so is a custom
// picture that can't be read, so one broken file doesn't cost the rest of the
// page its pictures. The single-picture route still reports that fault.
func (s *Service) ListProfilePictures(ctx context.Context, inv invocation.Invocation, ids []model.UserID) ([]DirectoryProfilePicture, error) {
	if len(ids) == 0 || len(ids) > MaxProfilePictureBatch {
		return nil, apperror.New("request.invalid")
	}
	seen := make(map[model.UserID]struct{}, len(ids))
	for _, id := range ids {
		if _, exists := seen[id]; !id.IsValid() || exists {
			return nil, apperror.New("request.invalid")
		}
		seen[id] = struct{}{}
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	pictures := make([]DirectoryProfilePicture, len(ids))
	var workers sync.WaitGroup
	count := min(profilePictureBatchWorkers, len(ids))
	for worker := range count {
		workers.Go(func() {
			for i := worker; i < len(ids) && ctx.Err() == nil; i += count {
				picture, err := s.readDirectoryProfilePicture(ctx, inv, ids[i])
				if err != nil {
					cancel(err)
					return
				}
				pictures[i] = picture
			}
		})
	}
	workers.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}

	items := make([]DirectoryProfilePicture, 0, len(pictures))
	for _, picture := range pictures {
		if len(picture.Content) > 0 {
			items = append(items, picture)
		}
	}
	return items, nil
}

func (s *Service) readDirectoryProfilePicture(ctx context.Context, inv invocation.Invocation, id model.UserID) (DirectoryProfilePicture, error) {
	content, err := s.getProfilePicture(ctx, inv, GetProfilePictureQuery{UserID: id, Size: 256})
	if fault, ok := apperror.As(err); ok {
		switch fault.Code() {
		case "authorization.denied", "resource.not_found":
			return DirectoryProfilePicture{}, nil
		}
	}
	if errors.Is(err, errUnreadablePicture) {
		return DirectoryProfilePicture{}, nil
	}
	if err != nil {
		return DirectoryProfilePicture{}, err
	}
	defer content.Body.Close()
	// Custom renditions are stored as JPEG and defaults drawn as SVG, both well
	// under this cap; anything else is left for the single-picture route rather
	// than inflating the batch.
	if (content.MediaType != "image/jpeg" && content.MediaType != "image/svg+xml") ||
		content.Size < 1 || content.Size > maxDirectoryPictureBytes {
		return DirectoryProfilePicture{}, nil
	}
	body, err := io.ReadAll(io.LimitReader(content.Body, content.Size+1))
	if err != nil || int64(len(body)) != content.Size {
		return DirectoryProfilePicture{}, nil
	}
	return DirectoryProfilePicture{UserID: id, MediaType: content.MediaType, Content: body}, nil
}

var profilePictureStoreErrors = apperror.StoreTable{
	NotFound:    "resource.not_found",
	Conflict:    "user.conflict",
	Unavailable: "profile_picture.unavailable",
}

func (s *Service) getProfilePictureState(ctx context.Context, userID model.UserID) (*store.ProfilePictureState, error) {
	query := store.ProfilePictureLookup{UserID: userID}
	if err := query.Validate(); err != nil {
		return nil, err
	}
	return s.files.GetProfilePictureState(ctx, query.UserID)
}

// defaultProfilePicture draws a User's default picture and returns it with its
// SHA-256, which is its ETag and what an upload over it must name in If-Match.
func defaultProfilePicture(seed string) ([]byte, string, error) {
	picture, err := DefaultProfilePictureSVG(seed)
	if err != nil {
		return nil, "", apperror.New("profile_picture.unavailable").Wrap(err)
	}
	return picture, fmt.Sprintf("%x", sha256.Sum256(picture)), nil
}
