// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package devseed

import (
	"encoding/base32"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/model"
)

func TestRekeyRehearsalExposesRetiringIDOnlyAfterProof(t *testing.T) {
	for _, tc := range []struct {
		name, proof string
		want        bool
	}{
		{"missing count", `{"non_primary_references":0,"retirement_safe":true}`, false},
		{"still in use", `{"non_primary_references":1,"retiring_references":1,"retirement_safe":false}`, false},
		{"successful", `{"non_primary_references":0,"retiring_references":0,"retirement_safe":true}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, primary, job := strings.Repeat("a", 32), strings.Repeat("b", 32), model.NewJobID().String()
			active := old
			r := unitRunner(t, func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "Bearer synthetic", req.Header.Get("Authorization"))
				switch req.Method + " " + req.URL.Path {
				case "GET /api/v1/mfa/keys":
					return response(200, fmt.Sprintf(`{"primary_key_id":"%s","required_primary_key_id":"%s","active":[{"key_id":"%s","credentials":3,"configured":true}]}`, primary, primary, active)), nil
				case "POST /api/v1/mfa/rekey":
					body, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					require.JSONEq(t, `{"retiring_key_id":"`+old+`"}`, string(body))
					return response(202, `{"job_id":"`+job+`"}`), nil
				case "GET /api/v1/mfa/rekey/" + job:
					active = primary
					return response(200, fmt.Sprintf(`{"job_id":"%s","status":"succeeded","primary_key_id":"%s","retiring_key_id":"%s","resealed":3,"proof":%s}`, job, primary, old, tc.proof)), nil
				default:
					t.Fatalf("unexpected route %s", req.URL.Path)
					return nil, nil
				}
			})
			r.state.Accounts["administrator"] = &account{Token: "synthetic"}
			dir := r.options.StateDir
			require.NoError(t, writeJSON(filepath.Join(dir, "rotation.json"), rotationRecord{Retiring: old}))
			err := r.rehearsePhase("rekey")
			retiring, readErr := os.ReadFile(filepath.Join(dir, "retire-key-id"))
			if !tc.want {
				require.Error(t, err)
				require.ErrorIs(t, readErr, os.ErrNotExist)
				return
			}
			require.NoError(t, err)
			require.NoError(t, readErr)
			require.Equal(t, old+"\n", string(retiring))
			var record rotationRecord
			raw, err := os.ReadFile(filepath.Join(dir, "rotation.json"))
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(raw, &record))
			require.Equal(t, rotationRecord{Retiring: old, Primary: primary, Job: job}, record)
		})
	}
}

func TestRekeyRehearsalUsesFreshAuthenticatorsAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		authenticator := func(name string) string {
			return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte("test-" + name))
		}
		primary := strings.Repeat("b", 32)
		initial := time.Now().Unix() / 30
		var logins []string
		r := unitRunner(t, func(req *http.Request) (*http.Response, error) {
			switch req.Method + " " + req.URL.Path {
			case "POST /api/v1/auth/login":
				require.Empty(t, req.Header.Get("Authorization"))
				require.Greater(t, time.Now().Unix()/30, initial)
				var request object
				require.NoError(t, json.NewDecoder(req.Body).Decode(&request))
				name := str(request, "login_id")
				want, err := totp(authenticator(name), time.Now())
				require.NoError(t, err)
				require.Equal(t, want, str(request, "mfa_code"))
				logins = append(logins, name)
				return response(200, fmt.Sprintf(`{"session":{"user_id":"%s","authentication_strength":"multi_factor"},"tokens":{"access_token":"%s-new"}}`, name, name)), nil
			case "GET /api/v1/mfa/keys":
				require.Equal(t, "Bearer administrator-new", req.Header.Get("Authorization"))
				return response(200, fmt.Sprintf(`{"primary_key_id":"%s","required_primary_key_id":"%s","active":[{"key_id":"%s","credentials":3,"configured":true}]}`, primary, primary, primary)), nil
			default:
				t.Fatalf("unexpected route %s", req.URL.Path)
				return nil, nil
			}
		})
		users := []string{"candidate-001", "academic-reader", "administrator"}
		for _, name := range users {
			r.state.Accounts[name] = &account{UserID: name, Username: name, MFASecret: authenticator(name), Token: "cached-session"}
		}
		require.NoError(t, r.verifyRehearsal(rotationRecord{Retiring: strings.Repeat("a", 32), Primary: primary}))
		require.Equal(t, users, logins)
	})
}
