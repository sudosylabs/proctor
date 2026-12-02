// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the Apache License, Version 2.0.
// See LICENSES/Apache-2.0.txt and NOTICE in the server module root for
// license and attribution information.
// SPDX-License-Identifier: Apache-2.0
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost service environment selection; see NOTICE.

package server

// ServiceEnvironment selects process behavior independently of persisted
// deployment configuration. Only dev skips Desktop login compatibility checks.
type ServiceEnvironment string

const (
	ServiceEnvironmentProduction ServiceEnvironment = "production"
	ServiceEnvironmentTest       ServiceEnvironment = "test"
	ServiceEnvironmentDev        ServiceEnvironment = "dev"
)

func (e ServiceEnvironment) valid() bool {
	return e == ServiceEnvironmentProduction || e == ServiceEnvironmentTest || e == ServiceEnvironmentDev
}
