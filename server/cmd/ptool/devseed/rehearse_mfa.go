// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package devseed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
)

// RehearseMFA exercises a disposable restored seed through the packaged
// server. The harness stops and restarts the server between the three phases.
func RehearseMFA(ctx context.Context, origin, dir, phase string, out io.Writer) error {
	if phase != "prepare" && phase != "rekey" && phase != "verify" {
		return errors.New("expected prepare, rekey or verify")
	}
	server, err := loopbackOrigin(origin)
	if err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("MFA rehearsal requires the private fixture directory")
	}
	unlock, err := lockState(filepath.Join(dir, "lock"))
	if err != nil {
		return err
	}
	defer unlock()
	var state journal
	if err = readRehearsalJSON(dir, "journal.json", &state); err != nil {
		return err
	}
	if !state.Ready || state.Server != server || state.InstitutionID == "" || state.Operations == nil ||
		state.validate() != nil || state.Accounts["administrator"] == nil {
		return errors.New("MFA rehearsal requires a completed matching development seed")
	}
	for _, name := range []string{"candidate-001", "academic-reader"} {
		if user := state.Accounts[name]; user == nil || user.MFASecret == "" {
			return errors.New("MFA rehearsal requires both enrolled fixture users")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	r := &runner{ctx: ctx, state: &state, options: Options{StateDir: dir}, client: localHTTPClient()}
	defer r.client.CloseIdleConnections()
	raw, err := r.get("/api/v1/discovery", "")
	if err != nil || str(nested(decode(raw), "institution"), "id") != state.InstitutionID {
		return errors.New("restored institution does not match the seed")
	}
	if err = r.rehearsePhase(phase); err != nil {
		return fmt.Errorf("MFA rehearsal %s: %w", phase, err)
	}
	_, err = fmt.Fprintln(out, "Packaged MFA rehearsal passed", phase)
	return err
}

func readRehearsalJSON(dir, name string, value any) error {
	path := filepath.Join(dir, name)
	if err := privateFile(path); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	decoder := json.NewDecoder(io.LimitReader(f, 32<<20))
	decoder.DisallowUnknownFields()
	if decoder.Decode(value) != nil {
		return errors.New("invalid private rehearsal record")
	}
	return nil
}

// The record contains public key IDs and the job ID, never key material.
type rotationRecord struct {
	Retiring string
	Primary  string
	Job      string
}

func (r *runner) rehearsePhase(phase string) error {
	dir := r.options.StateDir
	admin := r.state.Accounts["administrator"]
	var record rotationRecord
	if phase == "prepare" {
		if admin.MFASecret != "" {
			return errors.New("expected a pristine synthetic administrator")
		}
		// Activation upgrades this recent session to multi-factor.
		if err := r.enrollMFA("administrator", admin); err != nil {
			return err
		}
		first, err := r.rehearsalKeyState(admin.Token)
		if err != nil {
			return err
		}
		if first.Active[0].KeyID != first.Primary {
			return errors.New("fixture credentials do not use the generated primary")
		}
		record.Retiring = first.Primary
		return writeJSON(filepath.Join(dir, "rotation.json"), record)
	}
	if err := readRehearsalJSON(dir, "rotation.json", &record); err != nil {
		return err
	}
	if !secretseal.ValidKeyID(record.Retiring) {
		return errors.New("missing initial MFA primary identifier")
	}
	if phase == "verify" {
		return r.verifyRehearsal(record)
	}
	if err := r.rehearseRekey(admin.Token, &record); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "rotation.json"), record); err != nil {
		return err
	}
	// Only a successful proof makes an identifier available to --retire.
	f, err := os.OpenFile(filepath.Join(dir, "retire-key-id"), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, record.Retiring)
	return errors.Join(err, f.Close())
}

type rehearsalKeys struct {
	Primary  string `json:"primary_key_id"`
	Required string `json:"required_primary_key_id"`
	Active   []struct {
		KeyID       string `json:"key_id"`
		Credentials int    `json:"credentials"`
		Configured  bool   `json:"configured"`
	} `json:"active"`
}

func (r *runner) rehearsalKeyState(token string) (rehearsalKeys, error) {
	var keys rehearsalKeys
	raw, err := r.get("/api/v1/mfa/keys", token)
	if err != nil {
		return keys, err
	}
	if json.Unmarshal(raw, &keys) != nil || !secretseal.ValidKeyID(keys.Primary) || len(keys.Active) != 1 ||
		!keys.Active[0].Configured || keys.Active[0].Credentials != 3 {
		return keys, errors.New("expected three configured synthetic credentials under one key")
	}
	return keys, nil
}

func (r *runner) rehearseRekey(token string, record *rotationRecord) error {
	keys, err := r.rehearsalKeyState(token)
	if err != nil {
		return err
	}
	if keys.Primary == record.Retiring || keys.Active[0].KeyID != record.Retiring {
		return errors.New("rotation did not promote a fresh primary while retaining the original key")
	}
	record.Primary = keys.Primary
	body, _ := json.Marshal(object{"retiring_key_id": record.Retiring})
	raw, _, err := r.request(r.state.Server, http.MethodPost, "/api/v1/mfa/rekey", token, "", body, nil)
	if err != nil {
		return err
	}
	record.Job = str(decode(raw), "job_id")
	if !model.JobID(record.Job).IsValid() {
		return errors.New("MFA rekey did not return a job")
	}
	for {
		raw, err = r.get("/api/v1/mfa/rekey/"+record.Job, token)
		if err != nil {
			return err
		}
		result := decode(raw)
		switch str(result, "status") {
		case "queued", "running":
			select {
			case <-r.ctx.Done():
				return r.ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		case "succeeded":
			if !record.proven(result) {
				return errors.New("MFA rekey did not prove complete retirement")
			}
			return r.checkRotatedPrimary(token, *record)
		default:
			return errors.New("MFA rekey did not succeed")
		}
	}
}

func (record rotationRecord) proven(result object) bool {
	proof := nested(result, "proof")
	return str(result, "job_id") == record.Job && str(result, "primary_key_id") == record.Primary &&
		str(result, "retiring_key_id") == record.Retiring && result["resealed"] == float64(3) &&
		proof["retirement_safe"] == true && proof["retiring_references"] == float64(0) && proof["non_primary_references"] == float64(0)
}

func (r *runner) checkRotatedPrimary(token string, record rotationRecord) error {
	keys, err := r.rehearsalKeyState(token)
	if err != nil {
		return err
	}
	if keys.Primary == record.Retiring || keys.Primary != record.Primary || keys.Required != record.Primary || keys.Active[0].KeyID != record.Primary {
		return errors.New("the new MFA primary does not exclusively protect the fixture credentials")
	}
	return nil
}

func (r *runner) verifyRehearsal(record rotationRecord) error {
	// Never replay the counter consumed by enrollment, even on a fast restart.
	select {
	case <-r.ctx.Done():
		return r.ctx.Err()
	case <-time.After(time.Until(time.Now().Truncate(30 * time.Second).Add(31 * time.Second))):
	}
	var adminToken string
	for _, name := range []string{"candidate-001", "academic-reader", "administrator"} {
		a := r.state.Accounts[name]
		code, err := totp(a.MFASecret, time.Now())
		if err != nil {
			return err
		}
		body, _ := json.Marshal(object{"login_id": a.Username, "password": a.Password, "mfa_code": code, "client_type": "cli", "device_id": "mfa-rehearsal"})
		raw, _, err := r.request(r.state.Server, http.MethodPost, "/api/v1/auth/login", "", "", body, nil)
		if err != nil {
			return err
		}
		response := decode(raw)
		session := nested(response, "session")
		token := str(nested(response, "tokens"), "access_token")
		if token == "" || str(session, "user_id") != a.UserID || str(session, "authentication_strength") != "multi_factor" {
			return errors.New("fresh synthetic authenticator login was not confirmed")
		}
		if name == "administrator" {
			adminToken = token
		}
	}
	return r.checkRotatedPrimary(adminToken, record)
}
