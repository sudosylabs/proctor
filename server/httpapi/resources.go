// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"time"

	"github.com/sudosylabs/proctor/server/app"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/websocket"
)

// productionResources lists every resource of the production API. Keep the
// order: route-catalog review reads it.
func productionResources(
	application *app.App,
	health *app.Health,
	buildInfo BuildInfo,
	plugins Plugins,
	cookies route.Cookies,
	webSocket WebSocketTransport,
	binarySockets *websocket.Hub,
	logger *logging.Logger,
) []route.Resource {
	var settingsAPI settingsService
	if application.Settings != nil {
		settingsAPI = application.Settings
	}
	return []route.Resource{
		systemResourceWithApplication(health, buildInfo, plugins, application.Identity, time.Now),
		bootstrapResource(application.Identity),
		settingsResource(settingsAPI),
		executionHostsResource(settingsAPI),
		accessPolicyResource(application.Administration),
		desktopCompatibilityPolicyResource(application.Identity, application.DesktopPolicyPeople),
		retentionPolicyResource(application.Administration),
		pluginAdministrationResource(application.Administration),
		environmentProfileResource(application.Administration),
		assistantProfileResource(application.Administration),
		assistantProviderResource(application.Administration),
		retentionResource(application.Administration, application.AdministrationPeople),
		examRecordsResource(application.ExamRecords, application.ExamPeople),
		examExportsResource(application.ExamExports),
		authenticationResource(application.Onboarding, application.Identity, cookies),
		authenticationMethodResource(application.Identity, cookies),
		desktopAuthorizationResource(application.Identity, cookies),
		desktopReauthenticationResource(application.Identity, cookies),
		desktopRegistrationResource(application.Identity),
		externalAuthenticationResource(application.Identity, cookies),
		browserInvitationResource(application.Onboarding, cookies),
		userProfileResource(application.Users, application.Attempts, application.Identity, application.AdministrationPeople),
		userSettingsResource(application.Users),
		notificationResource(application.Notifications),
		userAdministrationResource(application.Identity, application.AdministrationPeople),
		sessionResource(application.Identity, cookies),
		sessionReauthenticationResource(application.Identity, cookies),
		mfaResource(application.Identity),
		mfaAdministrationResource(application.Identity),
		mfaKeyResource(application.Identity),
		personalAccessTokenResource(application.Identity),
		institutionResource(application.Academic),
		academicUnitResource(application.Academic, application.AdministrationPeople),
		examResource(application.ExamAuthoring, application.ExamPeople),
		examCopyResource(application.ExamCopies, application.ExamPeople),
		examRevisionResource(application.ExamPublication, application.ExamPeople),
		examSittingResource(application.Sittings, application.SittingPeople),
		examSittingAcrossResource(application.Sittings),
		examSittingCorrectionResource(application.Corrections),
		examResourceResource(application.Resources, application.ExamPeople),
		examStarterWorkspaceResource(application.StarterWorkspaces, application.ExamPeople),
		examAttemptResource(application.Attempts, application.AttemptParticipation, application.AttemptIntegrity,
			application.AttemptSubmission, application.AttemptWorkspace, application.AttemptPeople),
		examAttemptTerminalResource(application.Terminals, binarySockets, logger),
		examAttemptPreviewResource(application.Previews, binarySockets),
		examAttemptAssistantResource(application.Assistant),
		securityPreflightResource(application.AttemptIntegrity),
		nativeDeliveryResource(application.AttemptDelivery),
		browserDeliveryResource(application.AttemptDelivery),
		deliveryBudgetResource(application.AttemptDelivery),
		examIntegrityReviewResource(application.Reviews, application.ReviewPeople),
		examLiveEvidenceResource(application.Reviews, application.ReviewPeople),
		programmeResource(application.Academic),
		programmeLevelResource(application.Academic),
		academicPeriodResource(application.Academic),
		classResource(application.Academic, application.AdministrationPeople),
		affiliationResource(application.Academic),
		academicUnitMemberResource(application.Academic, application.AdministrationPeople),
		classMemberResource(application.Academic, application.AdministrationPeople),
		userMembershipResource(application.Academic),
		invitationResource(application.Onboarding, application.InvitationPeople),
		onboardingImportResource(application.Onboarding, application.OnboardingPeople),
		studentProgressionResource(application.Onboarding, application.ProgressionPeople),
		academicAdministrationBatchResource(application.Onboarding),
		academicAdministrationPreviewResource(application.Onboarding),
		roleResource(application.Administration),
		roleBindingResource(application.Administration),
		auditResource(application.Administration),
		searchResource(application.Search),
		recentItemsResource(application.Search),
		allowedActionResource(application.AllowedActions),
		jobResource(application.Jobs),
		mailResource(application.Mail),
		administrationCountsResource(application.Counts),
		webSocketResource(webSocket),
	}
}
