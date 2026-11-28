// Package event is the HTTP delivery layer of the platform event tenancy:
// admin-only routes gated per-permission (events.*), plus the public event images.
package event

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/delivery/controller/http/audit"
	"github.com/cybericebox/backend/internal/delivery/controller/http/middleware"
	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	utils "github.com/cybericebox/backend/internal/delivery/controller/http/utils"
	"github.com/cybericebox/backend/internal/delivery/repository/eventRepo"
	"github.com/cybericebox/backend/internal/delivery/repository/participantRepo"
	eventModel "github.com/cybericebox/backend/internal/model/event"
	eventConfigModel "github.com/cybericebox/backend/internal/model/eventConfig"
	eventContentModel "github.com/cybericebox/backend/internal/model/eventContent"
	eventFormModel "github.com/cybericebox/backend/internal/model/eventForm"
	eventManagerModel "github.com/cybericebox/backend/internal/model/eventManager"
	eventStandModel "github.com/cybericebox/backend/internal/model/eventStand"
	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	mediaModel "github.com/cybericebox/backend/internal/model/media"
	dispatchModel "github.com/cybericebox/backend/internal/model/notification/dispatch"
	emailModel "github.com/cybericebox/backend/internal/model/notification/email"
	inAppModel "github.com/cybericebox/backend/internal/model/notification/inapp"
	participantModel "github.com/cybericebox/backend/internal/model/participant"
	"github.com/cybericebox/backend/internal/model/rbac"
	adminAuditUseCase "github.com/cybericebox/backend/internal/useCase/adminAudit"
	eventUseCase "github.com/cybericebox/backend/internal/useCase/event"
	emailUseCase "github.com/cybericebox/backend/internal/useCase/notification/channels/email"
	"github.com/cybericebox/backend/pkg/labaccess"
	"github.com/cybericebox/backend/pkg/pagination"
)

type (
	Handler struct {
		useCase IUseCase
		prot    IProtection
	}

	IProtection interface {
		RequirePermission(required rbac.Permission) gin.HandlerFunc
		Route(decl authz.Decl, legacy gin.HandlerFunc) gin.HandlerFunc
	}

	IUseCase interface {
		previewUseCase
		GetEventStands(ctx context.Context, eventID uuid.UUID) (eventUseCase.StandsView, error)
		UpdateEventStandSettings(ctx context.Context, eventID uuid.UUID, timing eventStandModel.Timing, by uuid.UUID) (eventUseCase.StandsView, error)
		RecreateTeamStand(ctx context.Context, eventID, teamID, by uuid.UUID) (eventUseCase.StandTeamView, error)
		GetTeamStandDetail(ctx context.Context, eventID, teamID uuid.UUID) (eventUseCase.StandDetailView, error)
		ResetStandDevice(ctx context.Context, eventID, teamID, challengeID uuid.UUID, device string) error
		RescueStandDevice(ctx context.Context, eventID, teamID, challengeID uuid.UUID, device string, enable bool) error
		ListModeratorsChallenges(ctx context.Context, eventID uuid.UUID) ([]eventUseCase.ModeratorsChallengeView, error)
		GetModeratorsChallengeLabStatus(ctx context.Context, eventID, challengeID uuid.UUID) (exerciseModel.LabDeployStatus, error)
		GetModeratorsVPNProbeStatus(ctx context.Context, eventID, userID uuid.UUID) (eventUseCase.VPNProbeStatusView, error)
		GetModeratorsVPNConfig(ctx context.Context, eventID, userID uuid.UUID) (string, error)
		OpenModeratorsLabLink(ctx context.Context, eventID, userID, challengeID uuid.UUID, device string, port int32) (labaccess.Link, error)
		ListModeratorsBoard(ctx context.Context, eventID uuid.UUID) ([]eventUseCase.OwnChallengeView, error)
		GetModeratorsTeam(ctx context.Context, eventID uuid.UUID) (eventUseCase.ModeratorsTeamView, error)
		SubmitModeratorsChallenge(ctx context.Context, eventID, userID, challengeID uuid.UUID, in eventUseCase.SubmitChallengeInput) (eventUseCase.SubmitChallengeResult, error)
		ListModeratorsChallengeSolves(ctx context.Context, eventID, challengeID, cursor uuid.UUID, pageSize int) (eventUseCase.ChallengeSolvesPage, error)
		StreamModeratorsChallengeAttachment(ctx context.Context, eventID, challengeID, fileID uuid.UUID) (io.ReadCloser, mediaModel.File, error)
		CreateEvent(ctx context.Context, in eventUseCase.CreateEventInput) (eventUseCase.EventView, error)
		GetEvent(ctx context.Context, id uuid.UUID) (eventUseCase.EventView, error)
		ListEvents(ctx context.Context, f eventUseCase.ListEventsFilter) (eventUseCase.EventsListResult, error)
		UpdateEvent(ctx context.Context, id uuid.UUID, in eventUseCase.UpdateEventInput, updatedBy uuid.UUID) (eventUseCase.EventView, error)
		GetEventPublicName(ctx context.Context, id uuid.UUID) (string, error)
		UpdateEventPublicName(ctx context.Context, id uuid.UUID, name string, updatedBy uuid.UUID) (string, error)
		GetEventLifecycle(ctx context.Context, id uuid.UUID) (eventUseCase.EventLifecycleView, error)
		UpdateEventLifecycle(ctx context.Context, id uuid.UUID, in eventUseCase.UpdateLifecycleInput, updatedBy uuid.UUID) (eventUseCase.EventLifecycleView, error)
		GetEventScoringProfile(ctx context.Context, id uuid.UUID) (eventUseCase.EventScoringProfileView, error)
		SetEventInfrastructure(ctx context.Context, id uuid.UUID, allowed bool, by uuid.UUID) (eventUseCase.EventView, error)
		UpdateEventScoringProfile(ctx context.Context, id uuid.UUID, in eventUseCase.UpdateEventScoringProfileInput, updatedBy uuid.UUID) (eventUseCase.EventScoringProfileView, error)
		ArchiveEvent(ctx context.Context, id uuid.UUID, updatedBy uuid.UUID) (eventUseCase.EventView, error)
		RecordAdminAction(ctx context.Context, entry adminAuditUseCase.Entry) error
		EventFacets(
			ctx context.Context,
			field string,
			f eventUseCase.ListEventsFilter,
		) (map[string]int64, error)
		ListEventOrganizers(ctx context.Context) ([]eventRepo.Organizer, error)
		DeleteEvent(ctx context.Context, id uuid.UUID) error

		GetEventConfig(ctx context.Context, eventID uuid.UUID) (eventUseCase.EventConfigView, error)
		GetEventContent(ctx context.Context, eventID uuid.UUID) (eventUseCase.EventContentView, error)
		SaveLandingDraft(ctx context.Context, eventID uuid.UUID, document eventContentModel.Document) error
		PublishLanding(ctx context.Context, eventID uuid.UUID) error
		DiscardLandingDraft(ctx context.Context, eventID uuid.UUID) error
		// Live screens: screenID uuid.Nil is the event's first screen (the
		// single-screen routes).
		ListLiveScreens(ctx context.Context, eventID uuid.UUID, withLinks bool) ([]eventUseCase.LiveScreenSummaryView, error)
		GetLiveScreenEditor(ctx context.Context, eventID, screenID uuid.UUID) (eventUseCase.LiveScreenEditorView, error)
		CreateLiveScreen(ctx context.Context, eventID uuid.UUID, in eventUseCase.CreateLiveScreenInput) (eventUseCase.LiveScreenSummaryView, error)
		DuplicateLiveScreen(ctx context.Context, eventID, screenID uuid.UUID, name string) (eventUseCase.LiveScreenSummaryView, error)
		RenameLiveScreen(ctx context.Context, eventID, screenID uuid.UUID, name string) (eventUseCase.LiveScreenSummaryView, error)
		ReorderLiveScreens(ctx context.Context, eventID uuid.UUID, screenIDs []uuid.UUID) ([]eventUseCase.LiveScreenSummaryView, error)
		DeleteLiveScreen(ctx context.Context, eventID, screenID uuid.UUID) error
		SaveLiveLayoutDraft(ctx context.Context, eventID, screenID uuid.UUID, layout eventContentModel.LiveLayout) error
		PublishLiveLayout(ctx context.Context, eventID, screenID uuid.UUID) (eventContentModel.LiveLayout, error)
		UploadLiveLogo(ctx context.Context, eventID, userID uuid.UUID, reader io.Reader, size int64) (string, error)
		GetLiveScreenLink(ctx context.Context, eventID, screenID uuid.UUID) (*eventUseCase.LiveScreenLinkView, error)
		IssueLiveScreenLink(ctx context.Context, eventID, screenID, by uuid.UUID, expiry eventContentModel.LiveScreenExpiry) (eventUseCase.IssuedLiveScreenLinkView, error)
		RegenerateLiveScreenLink(ctx context.Context, eventID, screenID, by uuid.UUID) (eventUseCase.IssuedLiveScreenLinkView, error)
		RevokeLiveScreenLink(ctx context.Context, eventID, screenID uuid.UUID) error
		CreateEventPage(ctx context.Context, eventID uuid.UUID, in eventUseCase.EventPageInput) (eventUseCase.EventPageView, error)
		ListEventPages(ctx context.Context, eventID uuid.UUID) ([]eventUseCase.EventPageView, error)
		GetEventPage(ctx context.Context, eventID uuid.UUID, slug string) (eventUseCase.EventPageView, error)
		SaveEventPageDraft(ctx context.Context, eventID, pageID uuid.UUID, in eventUseCase.EventPageInput) (eventUseCase.EventPageView, error)
		PublishEventPage(ctx context.Context, eventID, pageID uuid.UUID) (eventUseCase.EventPageView, error)
		DiscardEventPageDraft(ctx context.Context, eventID, pageID uuid.UUID) error
		DeleteEventPage(ctx context.Context, eventID, pageID uuid.UUID) error
		UpdateEventConfig(ctx context.Context, eventID uuid.UUID, in eventUseCase.UpdateConfigInput, by uuid.UUID) (eventUseCase.EventConfigView, error)
		UpdateEventTheme(ctx context.Context, eventID uuid.UUID, brand, accent string, by uuid.UUID) (eventUseCase.EventConfigView, error)
		UploadEventBrandDraft(ctx context.Context, eventID, userID uuid.UUID, kind string, reader io.Reader, size int64) (uuid.UUID, error)
		SaveEventGeneral(ctx context.Context, eventID, userID uuid.UUID, input eventUseCase.EventGeneralInput) (eventUseCase.EventGeneralView, error)
		SaveEventAppearance(ctx context.Context, eventID, userID uuid.UUID, input eventUseCase.EventAppearanceInput) (eventUseCase.EventAppearanceView, error)
		CheckEventMedia(ctx context.Context, kind eventUseCase.EventMediaKind, eventID, fileID uuid.UUID) (bool, error)
		OpenEventMedia(ctx context.Context, fileID uuid.UUID) (io.ReadCloser, string, error)
		UploadEventLogo(ctx context.Context, eventID, userID uuid.UUID, reader io.Reader, size int64) (string, error)
		RemoveEventLogo(ctx context.Context, eventID uuid.UUID) error
		UploadEventPreviewPicture(ctx context.Context, eventID, userID uuid.UUID, reader io.Reader, size int64) (string, error)
		RemoveEventPreviewPicture(ctx context.Context, eventID, userID uuid.UUID) error
		UploadEventContentImage(ctx context.Context, eventID, userID uuid.UUID, reader io.Reader, size int64) (string, error)
		GetParticipantForm(ctx context.Context, eventID uuid.UUID) (eventUseCase.ParticipantFormView, error)
		GetTeamFields(ctx context.Context, eventID uuid.UUID) (eventUseCase.ParticipantFormView, error)
		GetParticipantStaffFields(ctx context.Context, eventID, userID uuid.UUID) (eventUseCase.StaffFieldsView, error)
		UpdateParticipantStaffFields(ctx context.Context, eventID, userID, actorID uuid.UUID, values map[string]any) (eventUseCase.StaffFieldsView, error)
		GetTeamStaffFields(ctx context.Context, eventID, teamID uuid.UUID) (eventUseCase.StaffFieldsView, error)
		UpdateTeamStaffFields(ctx context.Context, eventID, teamID, actorID uuid.UUID, values map[string]any) (eventUseCase.StaffFieldsView, error)
		ConfigureTeamFields(ctx context.Context, eventID uuid.UUID, in eventUseCase.ConfigureParticipantFormInput) (eventUseCase.ParticipantFormView, error)
		ConfigureParticipantForm(ctx context.Context, eventID uuid.UUID, in eventUseCase.ConfigureParticipantFormInput) (eventUseCase.ParticipantFormView, error)
		ListParticipantFormAnswers(ctx context.Context, eventID uuid.UUID) ([]eventUseCase.ParticipantFormAnswerView, error)
		UploadAnswerFile(ctx context.Context, eventID, actorID uuid.UUID, scope eventFormModel.AnswerScope, fieldKey, name string, r io.Reader) (eventUseCase.AnswerFileView, error)
		StreamManagedAnswerFile(ctx context.Context, eventID, fileID uuid.UUID) (io.ReadCloser, eventUseCase.AnswerFileView, error)
		InviteParticipants(ctx context.Context, eventID, by uuid.UUID, entries []eventUseCase.ParticipantInvitationInput, noEmail bool) ([]eventUseCase.ParticipantInvitationResult, error)
		InviteTeamMembers(ctx context.Context, eventID, teamID, by uuid.UUID, entries []eventUseCase.ParticipantInvitationInput, noEmail bool) ([]eventUseCase.ParticipantInvitationResult, error)
		ResendParticipantInvitation(ctx context.Context, eventID, userID, by uuid.UUID) (eventUseCase.ParticipantInvitationResult, error)
		RevokeParticipantInvitation(ctx context.Context, eventID, userID, by uuid.UUID) error
		AcceptParticipantInvitationFor(
			ctx context.Context,
			eventID, userID, by uuid.UUID,
		) (eventUseCase.JoinInfoView, error)
		ChangeParticipantInvitationEmail(
			ctx context.Context,
			eventID, userID, by uuid.UUID,
			newEmail string,
			noEmail bool,
		) (eventUseCase.ParticipantInvitationResult, error)
		GetEventReadiness(
			ctx context.Context,
			eventID uuid.UUID,
		) (eventUseCase.ReadinessView, error)
		GetTeamCopies(
			ctx context.Context,
			eventID, eventExerciseID uuid.UUID,
		) (eventUseCase.TeamCopiesView, error)
		SyncTeamCopies(
			ctx context.Context,
			eventID, eventExerciseID uuid.UUID,
		) (eventUseCase.TeamCopiesView, error)
		ListEventScheduleChanges(
			ctx context.Context,
			eventID uuid.UUID,
		) ([]eventUseCase.ScheduleChangeView, error)
		MoveParticipantToTeam(ctx context.Context, eventID, userID, toTeamID uuid.UUID) error
		GetTeamProfile(ctx context.Context, eventID, teamID uuid.UUID) (eventUseCase.TeamProfileView, error)
		SetTeamAdmission(ctx context.Context, eventID, teamID uuid.UUID, admittedManually bool) (eventUseCase.TeamView, error)
		SetTeamHidden(ctx context.Context, eventID, teamID uuid.UUID, hidden bool) (eventUseCase.TeamView, error)
		GetListColumns(ctx context.Context, eventID uuid.UUID, list string) ([]eventUseCase.ListColumnView, error)
		PutListColumns(ctx context.Context, eventID uuid.UUID, list string, columns []eventUseCase.ListColumnView, by uuid.UUID) ([]eventUseCase.ListColumnView, error)
		CreateEventForm(ctx context.Context, eventID uuid.UUID, in eventUseCase.CreateEventFormInput) (eventUseCase.EventFormView, error)
		ListEventForms(ctx context.Context, eventID uuid.UUID) ([]eventUseCase.EventFormView, error)
		GetEventForm(ctx context.Context, eventID, formID uuid.UUID) (eventUseCase.EventFormView, error)
		UpdateEventForm(ctx context.Context, eventID, formID uuid.UUID, in eventUseCase.CreateEventFormInput) (eventUseCase.EventFormView, error)
		ListEventFormAnswers(ctx context.Context, eventID, formID uuid.UUID) ([]eventUseCase.EventFormAnswerView, error)
		ListEventFormDeliveries(ctx context.Context, eventID, formID uuid.UUID) ([]eventUseCase.EventFormDeliveryView, error)
		AssignEventForm(ctx context.Context, eventID, formID uuid.UUID, in eventUseCase.CreateEventFormAssignmentInput) error
		ListParticipants(ctx context.Context, f eventUseCase.ListParticipantsFilter) (eventUseCase.ParticipantsListResult, error)
		GetParticipantDetail(ctx context.Context, eventID, userID uuid.UUID) (eventUseCase.ParticipantDetailView, error)
		SetIndividualParticipantHidden(ctx context.Context, eventID, userID uuid.UUID, hidden bool) error
		ListTeams(ctx context.Context, f eventUseCase.ListTeamsFilter) (eventUseCase.TeamsListResult, error)
		ListParticipantsTable(ctx context.Context, q eventUseCase.ParticipantsTableQuery) (eventUseCase.ParticipantsTableResult, error)
		ListTeamsTable(ctx context.Context, q eventUseCase.TeamsTableQuery) (eventUseCase.TeamsTableResult, error)
		AssignParticipantToTeam(ctx context.Context, eventID, teamID, userID uuid.UUID) error
		CreateManagedTeam(ctx context.Context, eventID uuid.UUID, in eventUseCase.CreateManagedTeamInput) (eventUseCase.TeamView, error)
		CreateManagedTeams(ctx context.Context, eventID, by uuid.UUID, in []eventUseCase.BatchTeamInput, dryRun, noEmail bool) (eventUseCase.BatchTeamsResult, error)
		UpdateManagedTeam(ctx context.Context, eventID, teamID uuid.UUID, in eventUseCase.UpdateManagedTeamInput) (eventUseCase.TeamView, error)
		RemoveParticipantFromTeam(ctx context.Context, eventID, teamID, userID uuid.UUID) error
		FormManagedTeam(ctx context.Context, eventID, teamID, moderatorID uuid.UUID) error
		FormManagedTeams(ctx context.Context, eventID, moderatorID uuid.UUID) (int, error)
		DeleteManagedTeam(ctx context.Context, eventID, teamID uuid.UUID) error
		TransferManagedTeamCaptaincy(ctx context.Context, eventID, teamID, newCaptainID uuid.UUID) error
		AttachExercise(ctx context.Context, eventID uuid.UUID, in eventUseCase.AttachExerciseInput, by uuid.UUID) (eventUseCase.EventExerciseView, error)
		ListEventExercises(ctx context.Context, eventID uuid.UUID) ([]eventUseCase.EventExerciseView, error)
		GetResourcePlan(ctx context.Context, eventID uuid.UUID) (eventUseCase.EventResourcePlan, error)
		ListPublishedExercisesForEvent(ctx context.Context, eventID uuid.UUID, filter eventUseCase.EventCatalogFilter) ([]eventUseCase.PublishedExerciseChoice, error)
		ListEventCatalogTags(ctx context.Context, eventID uuid.UUID, prefix string, limit int) ([]eventUseCase.EventCatalogTag, error)
		GetPublishedExercisePreviewForEvent(ctx context.Context, eventID, versionID uuid.UUID, variant int) (eventUseCase.PublishedExercisePreview, error)
		ReplaceEventExercise(ctx context.Context, eventID, eventExerciseID uuid.UUID, in eventUseCase.ReplaceEventExerciseInput, by uuid.UUID) (eventUseCase.EventExerciseView, error)
		UpdateEventExercise(ctx context.Context, eventID, eventExerciseID uuid.UUID, versionID *uuid.UUID, by uuid.UUID, recreateStands bool) (eventUseCase.EventExerciseView, error)
		PreviewEventExerciseUpdate(ctx context.Context, eventID, eventExerciseID uuid.UUID, versionID *uuid.UUID) (eventUseCase.EventExerciseUpdatePreview, error)
		ForkEventExercise(ctx context.Context, eventID, eventExerciseID, by uuid.UUID, recreateStands bool) (eventUseCase.EventExerciseView, error)
		RevertEventExercise(ctx context.Context, eventID, eventExerciseID, by uuid.UUID, recreateStands bool) (eventUseCase.EventExerciseView, error)
		DetachEventExercise(ctx context.Context, eventID, eventExerciseID uuid.UUID, confirmed bool, by uuid.UUID) error
		UpdateChallengeHintCosts(ctx context.Context, eventID, eventExerciseID, challengeID uuid.UUID, costs []eventUseCase.HintCostInput) (eventUseCase.EventChallengeView, error)
		ListHintUnlocks(ctx context.Context, eventID uuid.UUID) ([]eventUseCase.HintUnlockView, error)
		ListEventChallenges(ctx context.Context, eventID, eventExerciseID uuid.UUID) ([]eventUseCase.EventChallengeView, error)
		UpdateEventChallenge(ctx context.Context, eventID, eventExerciseID, challengeID uuid.UUID, in eventUseCase.UpdateEventChallengeInput) (eventUseCase.EventChallengeView, error)
		BulkUpdateChallengeScoring(ctx context.Context, eventID, eventExerciseID uuid.UUID, in eventUseCase.BulkUpdateChallengeScoringInput) error
		ReorderEventChallenges(ctx context.Context, eventID, eventExerciseID uuid.UUID, in eventUseCase.ReorderEventChallengesInput) error
		CreateChallengeGroup(ctx context.Context, eventID uuid.UUID, in eventUseCase.CreateChallengeGroupInput) (eventUseCase.ChallengeGroupView, error)
		ListChallengeGroups(ctx context.Context, eventID uuid.UUID) ([]eventUseCase.ChallengeGroupView, error)
		UpdateChallengeGroup(ctx context.Context, eventID, groupID uuid.UUID, in eventUseCase.UpdateChallengeGroupInput) (eventUseCase.ChallengeGroupView, error)
		ReorderChallengeGroups(ctx context.Context, eventID uuid.UUID, in eventUseCase.ReorderChallengeGroupsInput) error
		ReorderGroupChallenges(ctx context.Context, eventID uuid.UUID, in eventUseCase.ReorderGroupChallengesInput) error
		SetEventExerciseVisibility(ctx context.Context, eventID, eventExerciseID uuid.UUID, published bool) error
		BulkSetEventExerciseVisibility(ctx context.Context, eventID uuid.UUID, ids []uuid.UUID, published bool) ([]eventUseCase.BulkExerciseResult, error)
		BulkSetEventExerciseScoring(ctx context.Context, eventID uuid.UUID, ids []uuid.UUID, override *eventModel.ScoringProfile) ([]eventUseCase.BulkExerciseResult, error)
		BulkDetachEventExercises(ctx context.Context, eventID uuid.UUID, ids []uuid.UUID, confirmed bool, by uuid.UUID) ([]eventUseCase.BulkExerciseResult, error)
		SetEventExerciseStage(ctx context.Context, eventID, eventExerciseID uuid.UUID, stageID *uuid.UUID) (eventUseCase.EventExerciseView, error)
		ListEventStages(ctx context.Context, eventID uuid.UUID) ([]eventUseCase.EventStageView, error)
		CreateEventStage(ctx context.Context, eventID uuid.UUID, in eventUseCase.CreateStageInput) (eventUseCase.EventStageView, error)
		UpdateEventStage(ctx context.Context, eventID, stageID uuid.UUID, in eventUseCase.UpdateStageInput) (eventUseCase.EventStageView, error)
		DeleteEventStage(ctx context.Context, eventID, stageID uuid.UUID) error
		DeleteChallengeGroup(ctx context.Context, eventID, groupID uuid.UUID) error
		UpdateEventChallengeRelations(ctx context.Context, eventID, eventExerciseID, challengeID uuid.UUID, in eventUseCase.UpdateEventChallengeRelationsInput) error
		ApproveParticipant(ctx context.Context, eventID, userID, by uuid.UUID) error
		RejectParticipant(ctx context.Context, eventID, userID, by uuid.UUID) error
		ListEventManagers(ctx context.Context, eventID uuid.UUID) ([]eventUseCase.EventManagerView, error)
		SetEventManager(ctx context.Context, eventID uuid.UUID, in eventUseCase.SetEventManagerInput) (eventUseCase.EventManagerView, error)
		RemoveEventManager(ctx context.Context, eventID, userID uuid.UUID) error
		ListSolutionAttempts(ctx context.Context, f eventUseCase.ListSolutionAttemptsFilter) (eventUseCase.SolutionAttemptsListResult, error)
		ListNotificationSubscriptions(ctx context.Context, eventID uuid.UUID) ([]eventUseCase.NotificationSubscriptionView, error)
		UpsertNotificationSubscription(ctx context.Context, eventID uuid.UUID, in eventUseCase.UpsertNotificationSubscriptionInput) (eventUseCase.NotificationSubscriptionView, error)
		ResetNotificationSubscription(ctx context.Context, eventID uuid.UUID, signalType, channel string) error
		ListEventEmailTemplates(ctx context.Context, eventID uuid.UUID, filter emailModel.ListFilter) ([]eventUseCase.EventEmailTemplateView, error)
		CreateEventEmailTemplate(ctx context.Context, eventID uuid.UUID, in emailModel.CreateTemplateInput) (emailModel.EmailTemplate, error)
		GetEventEmailTemplate(ctx context.Context, eventID, templateID uuid.UUID) (eventUseCase.EventEmailTemplateView, error)
		CustomizeEventEmailTemplate(ctx context.Context, eventID, platformTemplateID, updatedBy uuid.UUID) (emailModel.EmailTemplate, error)
		SendEventEmailTemplateTest(ctx context.Context, eventID, templateID, userID uuid.UUID) (string, error)
		UpdateEventEmailTemplate(ctx context.Context, eventID uuid.UUID, in emailModel.UpdateTemplateInput) (emailModel.EmailTemplate, error)
		DeleteEventEmailTemplate(ctx context.Context, eventID, templateID uuid.UUID) error
		ResetEventEmailTemplateType(ctx context.Context, eventID uuid.UUID, notificationType string) error
		PublishEventEmailTemplate(ctx context.Context, eventID, templateID, updatedBy uuid.UUID) (emailModel.EmailTemplate, error)
		RollbackEventEmailTemplate(ctx context.Context, eventID, sourceID, updatedBy uuid.UUID) (emailModel.EmailTemplate, error)
		PreviewEventEmail(ctx context.Context, eventID uuid.UUID, in emailUseCase.PreviewInput) (emailUseCase.PreviewOutput, error)
		EventPreviewValues(ctx context.Context, eventID uuid.UUID) (map[string]string, error)
		ListEventEmailPresets(ctx context.Context, eventID uuid.UUID) ([]emailModel.BlockPreset, error)
		StreamEventEmailImage(ctx context.Context, eventID, fileID uuid.UUID) (io.ReadCloser, mediaModel.File, error)
		UploadEventEmailImage(ctx context.Context, eventID, templateID, userID uuid.UUID, reader io.Reader, name string) (mediaModel.File, error)
		EventEmailBrandLogo(ctx context.Context, eventID uuid.UUID) (data []byte, contentType string, err error)
		ListEventInAppTemplates(ctx context.Context, eventID uuid.UUID, filter inAppModel.ListFilter) ([]eventUseCase.EventInAppTemplateView, error)
		CreateEventInAppTemplate(ctx context.Context, eventID uuid.UUID, in inAppModel.CreateTemplateInput) (inAppModel.InAppTemplate, error)
		GetEventInAppTemplate(ctx context.Context, eventID, templateID uuid.UUID) (eventUseCase.EventInAppTemplateView, error)
		CustomizeEventInAppTemplate(ctx context.Context, eventID, platformTemplateID, updatedBy uuid.UUID) (inAppModel.InAppTemplate, error)
		UpdateEventInAppTemplate(ctx context.Context, eventID uuid.UUID, in inAppModel.UpdateTemplateInput) (inAppModel.InAppTemplate, error)
		DeleteEventInAppTemplate(ctx context.Context, eventID, templateID uuid.UUID) error
		ResetEventInAppTemplateType(ctx context.Context, eventID uuid.UUID, notificationType string) error
		PublishEventInAppTemplate(ctx context.Context, eventID, templateID, updatedBy uuid.UUID) (inAppModel.InAppTemplate, error)
		RollbackEventInAppTemplate(ctx context.Context, eventID, sourceID, updatedBy uuid.UUID) (inAppModel.InAppTemplate, error)
		DecideSolutionAttempt(ctx context.Context, eventID, attemptID uuid.UUID, in eventUseCase.DecideSolutionAttemptInput) (eventUseCase.SolutionAttemptDecisionView, error)
		AnnulSolve(ctx context.Context, eventID, teamID, challengeID uuid.UUID, reason string, by uuid.UUID) (eventUseCase.AnnulSolveView, error)
		GetSolutionAttemptsStamp(ctx context.Context, eventID uuid.UUID) (eventUseCase.SolutionAttemptsStampView, error)
		GetManageResults(ctx context.Context, eventID uuid.UUID) (eventUseCase.ManageResultsView, error)
		GetResultsSettings(ctx context.Context, eventID uuid.UUID) (eventUseCase.ResultsSettingsView, error)
		UpdateResultsSettings(ctx context.Context, eventID uuid.UUID, visibility eventConfigModel.Visibility, in eventConfigModel.ResultsSettings, by uuid.UUID) (eventUseCase.ResultsSettingsView, error)
		SetResultsOpened(ctx context.Context, eventID uuid.UUID, opened bool, by uuid.UUID) (eventUseCase.ResultsSettingsView, error)
		RequireManageEvent(ctx context.Context, eventID, userID uuid.UUID) error
		RequireReadEvent(ctx context.Context, eventID, userID uuid.UUID) error
	}
)

func NewEventAPIHandler(useCase IUseCase, prot IProtection) *Handler {
	return &Handler{useCase: useCase, prot: prot}
}

func (h *Handler) Init(router *gin.RouterGroup) {
	h.initPreviewAPI(router)
	// The platform side of events declares its keys from Appendix A.3.6 of the access spec; the event media are
	// public routes that read the visibility of the event pages (§4.5).
	ev := router.Group("events")
	{
		ev.GET("", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventsList).WithData(authz.EventsRead, authz.EventsArchivedRead), h.prot.RequirePermission(rbac.PermEventsRead)), h.list)
		ev.GET(":id/logo/:fileID", h.prot.Route(authz.PublicRoute(authz.PublicPages), h.prot.RequirePermission(rbac.PermEventContentRead)), middleware.PublicMedia, h.serveEventMedia(logoMedia))
		ev.GET(":id/favicon/:fileID", h.prot.Route(authz.PublicRoute(authz.PublicPages), h.prot.RequirePermission(rbac.PermEventContentRead)), middleware.PublicMedia, h.serveEventMedia(faviconMedia))
		ev.GET(":id/preview-picture/:fileID", h.prot.Route(authz.PublicRoute(authz.PublicPages), h.prot.RequirePermission(rbac.PermEventContentRead)), middleware.PublicMedia, h.serveEventMedia(previewMedia))
		ev.GET(":id/content-images/:fileID", h.prot.Route(authz.PublicRoute(authz.PublicPages), h.prot.RequirePermission(rbac.PermEventContentRead)), middleware.PublicMedia, h.serveEventMedia(contentMedia))
		ev.POST("", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventsCreate), h.prot.RequirePermission(rbac.PermEventsWrite)), h.create)
		ev.POST("bulk/archive", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventsArchive), h.prot.RequirePermission(rbac.PermEventsWrite)), h.bulkArchive)
		ev.GET("facets", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventsList), h.prot.RequirePermission(rbac.PermEventsRead)), h.facets)
		ev.GET("organizers", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventsList), h.prot.RequirePermission(rbac.PermEventsRead)), h.organizers)

		ev.GET(":id", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventsRead).WithData(authz.EventsArchivedRead), h.prot.RequirePermission(rbac.PermEventsRead)), h.get)
		ev.PUT(":id", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventsSettingsUpdate), h.prot.RequirePermission(rbac.PermEventsWrite)), h.update)
		ev.POST(":id/archive", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventsArchive), h.prot.RequirePermission(rbac.PermEventsWrite)), h.archive)
		ev.DELETE(":id", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventsDelete).WithData(authz.EventsArchivedRead), h.prot.RequirePermission(rbac.PermEventsWrite)), h.delete)

		// The platform-side event routes: only a platform grant admits (the platform key, or an event key at platform scope).
		// Event staff use /manage; keys mode must not open these to an event grant (review of PR 356).
		ev.GET(":id/config", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventsRead, authz.EventSettingsRead), h.prot.RequirePermission(rbac.PermEventsRead)), h.getConfig)
		ev.PUT(":id/config", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventsSettingsUpdate), h.prot.RequirePermission(rbac.PermEventsWrite)), h.requireWritableEvent, h.updateConfig)
		ev.PUT(":id/infrastructure", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventsSettingsUpdate), h.prot.RequirePermission(rbac.PermEventsWrite)), h.requireWritableEvent, h.setInfrastructure)
		ev.PUT(":id/theme", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventsSettingsUpdate), h.prot.RequirePermission(rbac.PermEventsWrite)), h.requireWritableEvent, h.updateTheme)
		ev.GET(":id/managers", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventsRead), h.prot.RequirePermission(rbac.PermEventsRead)), h.listManagers)
		ev.PUT(":id/managers/:userID", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventsStaffUpdate), h.prot.RequirePermission(rbac.PermEventsWrite)), h.setManager)
		ev.DELETE(":id/managers/:userID", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventsStaffDelete), h.prot.RequirePermission(rbac.PermEventsWrite)), h.removeManager)
		ev.GET(":id/participants", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventParticipantsList).WithData(authz.EventPersonalDataRead), h.prot.RequirePermission(rbac.PermEventsRead)), h.listParticipants)
		ev.GET(":id/solution-attempts", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventAttemptsRead).WithData(authz.EventAttemptsAnswersRead), h.prot.RequirePermission(rbac.PermEventsSolutionAttemptsRead)), h.listSolutionAttempts)
		ev.PATCH(":id/solution-attempts/:attemptID/decision", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventAttemptsUpdate), h.prot.RequirePermission(rbac.PermEventsSolutionAttemptsWrite)), h.decideSolutionAttempt)
		ev.POST(":id/participants/:userID/approve", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventParticipantsUpdate), h.prot.RequirePermission(rbac.PermEventsWrite)), h.requireWritableEvent, h.approveParticipant)
		ev.POST(":id/participants/:userID/reject", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.EventParticipantsDelete), h.prot.RequirePermission(rbac.PermEventsWrite)), h.rejectParticipant)

		manage := ev.Group(":id/manage", h.prot.RequirePermission(rbac.PermSelf))
		manage.GET("access", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventRead), nil), h.requireRead, h.getManagementAccess)
		manage.GET("name", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventRead), nil), h.requireRead, h.getPublicName)
		manage.PUT("name", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate), nil), h.requireManage, h.updatePublicName)
		manage.GET("config", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsRead), nil), h.requireRead, h.getConfig)
		manage.GET("content", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesRead), nil), h.requireRead, h.getContent)
		manage.GET("content/variables", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesRead), nil), h.requireRead, h.getContentVariables)
		manage.PUT("content/landing", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.saveLandingDraft)
		manage.POST("content/landing/publish", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.publishLanding)
		manage.DELETE("content/landing/draft", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.discardLandingDraft)
		manage.GET("content/live", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesRead), nil), h.requireRead, h.getLiveLayoutEditor)
		manage.GET("content/live/version", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesRead), nil), h.requireRead, h.getLiveLayoutVersion)
		manage.PUT("content/live", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.saveLiveLayoutDraft)
		manage.POST("content/live/publish", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.publishLiveLayout)
		manage.POST("content/live/logos", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.uploadLiveLogo)
		manage.GET("content/live/screen-link", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.getLiveScreenLink)
		manage.POST("content/live/screen-link", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.issueLiveScreenLink)
		manage.POST("content/live/screen-link/regenerate", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.regenerateLiveScreenLink)
		manage.DELETE("content/live/screen-link", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesDelete), nil), h.requireManage, h.revokeLiveScreenLink)
		// Several screens per event; the routes above are its first screen.
		manage.GET("content/live/screens", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesRead), nil), h.requireRead, h.listLiveScreens)
		manage.POST("content/live/screens", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.createLiveScreen)
		manage.PUT("content/live/screen-order", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.reorderLiveScreens)
		manage.GET("content/live/screens/:screenID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesRead), nil), h.requireRead, h.getLiveScreenEditor)
		manage.PATCH("content/live/screens/:screenID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.renameLiveScreen)
		manage.DELETE("content/live/screens/:screenID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesDelete), nil), h.requireManage, h.deleteLiveScreen)
		manage.POST("content/live/screens/:screenID/duplicate", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.duplicateLiveScreen)
		manage.GET("content/live/screens/:screenID/version", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesRead), nil), h.requireRead, h.getLiveScreenVersion)
		manage.PUT("content/live/screens/:screenID/draft", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.saveLiveScreenDraft)
		manage.POST("content/live/screens/:screenID/publish", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.publishLiveScreen)
		manage.GET("content/live/screens/:screenID/link", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.getLiveScreenLinkOf)
		manage.POST("content/live/screens/:screenID/link", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.issueLiveScreenLinkOf)
		manage.POST("content/live/screens/:screenID/link/regenerate", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.regenerateLiveScreenLinkOf)
		manage.DELETE("content/live/screens/:screenID/link", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesDelete), nil), h.requireManage, h.revokeLiveScreenLinkOf)
		manage.GET("pages", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesRead), nil), h.requireRead, h.listEventPages)
		manage.POST("pages", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.createEventPage)
		manage.GET("pages/:slug", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesRead), nil), h.requireRead, h.getEventPage)
		manage.PUT("pages/:pageID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.saveEventPageDraft)
		manage.POST("pages/:pageID/publish", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.publishEventPage)
		manage.DELETE("pages/:pageID/draft", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.discardEventPageDraft)
		manage.DELETE("pages/:pageID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesDelete), nil), h.requireManage, h.deleteEventPage)
		manage.PUT("config", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate), nil), h.requireManage, h.updateConfig)
		manage.PUT("theme", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate), nil), h.requireManage, h.updateTheme)
		manage.POST("brand-drafts/:kind", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate), nil), h.requireManage, h.uploadEventBrandDraft)
		manage.PUT("general", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate), nil), h.requireManage, h.saveEventGeneral)
		manage.PUT("appearance", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate), nil), h.requireManage, h.saveEventAppearance)
		manage.POST("logo", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate), nil), h.requireManage, h.uploadEventLogo)
		manage.DELETE("logo", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate), nil), h.requireManage, h.removeEventLogo)
		manage.POST("preview-picture", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate), nil), h.requireManage, h.uploadEventPreviewPicture)
		manage.POST("content-images", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventPagesUpdate), nil), h.requireManage, h.uploadEventContentImage)
		manage.DELETE("preview-picture", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate), nil), h.requireManage, h.removeEventPreviewPicture)
		manage.GET("participant-form", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventFormsRead), nil), h.requireRead, h.getParticipantForm)
		manage.PUT("participant-form", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventFormsUpdate), nil), h.requireManage, h.configureParticipantForm)
		manage.GET("team-fields", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventFormsRead), nil), h.requireRead, h.getTeamFields)
		manage.PUT("team-fields", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventFormsUpdate), nil), h.requireManage, h.configureTeamFields)
		manage.GET("participant-form/answers", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsRead), nil), h.requireRead, h.listParticipantFormAnswers)
		manage.GET("participants/:userID/staff-fields", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsRead).WithData(authz.EventPersonalDataRead), nil), h.requireRead, h.getParticipantStaffFields)
		manage.PUT("participants/:userID/staff-fields", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsUpdate), nil), h.requireManage, h.updateParticipantStaffFields)
		manage.GET("teams/:teamID/staff-fields", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsRead), nil), h.requireRead, h.getTeamStaffFields)
		manage.PUT("teams/:teamID/staff-fields", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsUpdate), nil), h.requireManage, h.updateTeamStaffFields)
		manage.POST("answer-files", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsUpdate, authz.EventTeamsUpdate), nil), h.requireManage, h.uploadManagedAnswerFile)
		manage.GET("answer-files/:fileID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsRead, authz.EventTeamsRead), nil), h.requireRead, h.downloadManagedAnswerFile)
		manage.GET("forms", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventFormsRead), nil), h.requireRead, h.listForms)
		manage.POST("forms", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventFormsUpdate), nil), h.requireManage, h.createForm)
		manage.GET("forms/:formID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventFormsRead), nil), h.requireRead, h.getForm)
		manage.PUT("forms/:formID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventFormsUpdate), nil), h.requireManage, h.updateForm)
		manage.GET("forms/:formID/answers", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsRead), nil), h.requireRead, h.listFormAnswers)
		manage.GET("forms/:formID/deliveries", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventFormsRead), nil), h.requireRead, h.listFormDeliveries)
		manage.POST("forms/:formID/deliveries", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventFormsUpdate), nil), h.requireManage, h.assignForm)
		manage.GET("lifecycle", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsRead), nil), h.requireRead, h.getLifecycle)
		manage.GET("lifecycle/changes", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsRead), nil), h.requireRead, h.listScheduleChanges)
		manage.GET("readiness", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventRead), nil), h.requireRead, h.getReadiness)
		manage.PUT("lifecycle", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate), nil), h.requireManage, h.updateLifecycle)
		manage.GET("scoring", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsRead), nil), h.requireRead, h.getScoringProfile)
		manage.PUT("scoring", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate), nil), h.requireManage, h.updateScoringProfile)
		manage.GET("participants", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsList).WithData(authz.EventPersonalDataRead), nil), h.requireRead, h.listParticipants)
		manage.GET("participants/:userID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsRead).WithData(authz.EventPersonalDataRead), nil), h.requireRead, h.getParticipantDetail)
		manage.POST("participants/invitations", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsUpdate), nil), h.requireManage, h.inviteParticipants)
		manage.POST("teams/:teamID/invitations", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsUpdate), nil), h.requireManage, h.inviteParticipants)
		manage.POST("participants/:userID/invitation/resend", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsUpdate), nil), h.requireManage, h.resendInvitation)
		manage.DELETE("participants/:userID/invitation", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsDelete), nil), h.requireManage, h.revokeInvitation)
		manage.POST(
			"participants/:userID/invitation/accept",
			h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsUpdate), nil),
			h.requireManage,
			h.acceptInvitationFor,
		)
		manage.PUT(
			"participants/:userID/invitation/email",
			h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsUpdate), nil),
			h.requireManage,
			h.changeInvitationEmail,
		)
		manage.PUT("participants/:userID/team/:teamID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsUpdate), nil), h.requireManage, h.moveParticipantToTeam)
		manage.GET("list-columns/:list", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsRead), nil), h.requireRead, h.getListColumns)
		manage.PUT("list-columns/:list", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventSettingsUpdate), nil), h.requireManage, h.putListColumns)
		// Viewers read the journal without submitted answers and expected flags.
		manage.GET("solution-attempts", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventAttemptsRead).WithData(authz.EventAttemptsAnswersRead), nil), h.requireRead, h.listManageSolutionAttempts)
		// Exports take data out of the system: owners and write moderators only, never a viewer (observer).
		manage.GET("solution-attempts/export.csv", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventExport).WithData(authz.EventAttemptsAnswersRead), nil), h.requireExport, h.exportSolutionAttempts)
		manage.GET("solution-attempts/live", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventAttemptsRead).WithData(authz.EventAttemptsAnswersRead), nil), h.requireRead, h.liveSolutionAttempts)
		manage.POST("solution-attempts/annul", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventAttemptsUpdate), nil), h.requireManage, h.annulSolve)
		manage.PATCH("solution-attempts/:attemptID/decision", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventAttemptsUpdate), nil), h.requireManage, h.decideSolutionAttempt)
		// Moderators' own results: always live, every team (R4).
		manage.GET("results", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventScoreboardRead), nil), h.requireRead, h.getManageResults)
		manage.GET("results/export.csv", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventExport).WithData(authz.EventAttemptsAnswersRead), nil), h.requireExport, h.exportManageResults)
		manage.PUT("results/opened", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventScoreboardUpdate), nil), h.requireManage, h.setResultsOpened)
		manage.GET("results-settings", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventScoreboardRead), nil), h.requireRead, h.getResultsSettings)
		manage.PUT("results-settings", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventScoreboardUpdate), nil), h.requireManage, h.updateResultsSettings)
		manage.GET("teams", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsRead), nil), h.requireRead, h.listTeams)
		manage.GET("teams/:teamID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsRead), nil), h.requireRead, h.getTeamProfile)
		manage.POST("teams", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsUpdate), nil), h.requireManage, h.createManagedTeam)
		manage.POST("teams/batch", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsUpdate), nil), h.requireManage, h.createManagedTeams)
		manage.POST("teams/form", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsUpdate), nil), h.requireManage, h.formManagedTeams)
		manage.PUT("teams/:teamID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsUpdate), nil), h.requireManage, h.updateManagedTeam)
		manage.DELETE("teams/:teamID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsDelete), nil), h.requireManage, h.deleteManagedTeam)
		manage.POST("teams/:teamID/members/:userID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsUpdate), nil), h.requireManage, h.assignParticipantToTeam)
		manage.DELETE("teams/:teamID/members/:userID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsDelete), nil), h.requireManage, h.removeParticipantFromTeam)
		manage.PUT("teams/:teamID/captain/:userID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsUpdate), nil), h.requireManage, h.transferManagedTeamCaptaincy)
		manage.PUT("teams/:teamID/admission", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsUpdate), nil), h.requireManage, h.setTeamAdmission)
		manage.PUT("teams/:teamID/hidden", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsUpdate), nil), h.requireManage, h.setTeamHidden)
		manage.POST("teams/:teamID/form", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTeamsUpdate), nil), h.requireManage, h.formManagedTeam)
		manage.GET("notification-subscriptions", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsRead), nil), h.requireRead, h.listNotificationSubscriptions)
		manage.GET("notification-types", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsRead), nil), h.requireRead, h.listNotificationTypes)
		manage.PUT("notification-subscriptions", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.upsertNotificationSubscription)
		manage.DELETE("notification-subscriptions/:signalType/:channel", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.resetNotificationSubscription)
		manage.GET("notification-templates/email", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsRead), nil), h.requireRead, h.listEventEmailTemplates)
		manage.POST("notification-templates/email", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.createEventEmailTemplate)
		// Static preview/image/logo segments sit beside the ":templateID" param
		// routes (as on the platform template API).
		// A preview renders the whole email on every edit: bounded per user, so a read-only account cannot turn it
		// into a load generator.
		manage.POST("notification-templates/email/preview", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsRead), nil), h.requireRead, middleware.RateLimitPerUser(emailPreviewsPerMinute, time.Minute), h.previewEventEmail)
		manage.GET("notification-templates/email/presets", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsRead), nil), h.requireRead, h.listEventEmailPresets)
		manage.POST("notification-templates/email/:templateID/images", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.uploadEventEmailImage)
		manage.GET("notification-templates/email/images/:fileID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsRead), nil), h.requireRead, middleware.SameSiteResource, h.streamEventEmailImage)
		manage.GET("notification-templates/email/brand/logo", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsRead), nil), h.requireRead, middleware.SameSiteResource, h.eventEmailBrandLogo)
		manage.GET("notification-templates/email/:templateID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsRead), nil), h.requireRead, h.getEventEmailTemplate)
		manage.PUT("notification-templates/email/:templateID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.updateEventEmailTemplate)
		manage.DELETE("notification-templates/email/:templateID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsDelete), nil), h.requireManage, h.deleteEventEmailTemplate)
		manage.DELETE("notification-templates/email/type/:notificationType", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.resetEventEmailTemplateType)
		manage.POST("notification-templates/email/:templateID/publish", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.publishEventEmailTemplate)
		manage.POST("notification-templates/email/:templateID/rollback", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.rollbackEventEmailTemplate)
		manage.POST("notification-templates/email/:templateID/customize", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.customizeEventEmailTemplate)
		manage.POST("notification-templates/email/:templateID/test", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.testEventEmailTemplate)
		manage.GET("notification-templates/in-app", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsRead), nil), h.requireRead, h.listEventInAppTemplates)
		manage.POST("notification-templates/in-app", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.createEventInAppTemplate)
		manage.GET("notification-templates/in-app/:templateID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsRead), nil), h.requireRead, h.getEventInAppTemplate)
		manage.PUT("notification-templates/in-app/:templateID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.updateEventInAppTemplate)
		manage.DELETE("notification-templates/in-app/:templateID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsDelete), nil), h.requireManage, h.deleteEventInAppTemplate)
		manage.DELETE("notification-templates/in-app/type/:notificationType", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.resetEventInAppTemplateType)
		manage.POST("notification-templates/in-app/:templateID/publish", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.publishEventInAppTemplate)
		manage.POST("notification-templates/in-app/:templateID/rollback", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.rollbackEventInAppTemplate)
		manage.POST("notification-templates/in-app/:templateID/customize", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventCommsUpdate), nil), h.requireManage, h.customizeEventInAppTemplate)
		manage.GET("exercises", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksList), nil), h.requireRead, h.listEventExercises)
		manage.GET("resource-plan", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsRead), nil), h.requireRead, h.getResourcePlan)
		manage.GET("exercise-catalog", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventExercisesList).WithData(authz.EventExercisesRead), nil), h.requireRead, h.listPublishedExercisesForEvent)
		manage.GET("exercise-catalog/tags", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventExercisesList).WithData(authz.EventExercisesRead), nil), h.requireRead, h.listEventCatalogTags)
		manage.GET("exercise-catalog/:versionID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventExercisesList).WithData(authz.EventExercisesRead), nil), h.requireRead, h.getPublishedExercisePreviewForEvent)
		manage.POST("exercises", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.attachExercise)
		manage.POST("exercises/:exerciseID/replace", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.replaceEventExercise)
		manage.POST("exercises/:exerciseID/update", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.updateEventExercise)
		manage.POST("exercises/:exerciseID/update/preview", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.previewEventExerciseUpdate)
		manage.POST("exercises/:exerciseID/fork", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.forkEventExercise)
		manage.POST("exercises/:exerciseID/revert", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.revertEventExercise)
		manage.DELETE("exercises/:exerciseID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksDelete), nil), h.requireManage, h.detachEventExercise)
		manage.PUT("exercises/bulk/visibility", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.bulkSetEventExerciseVisibility)
		manage.PUT("exercises/bulk/scoring", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.bulkSetEventExerciseScoring)
		manage.POST("exercises/bulk/detach", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksDelete), nil), h.requireManage, h.bulkDetachEventExercises)
		manage.PUT("exercises/:exerciseID/challenges/:challengeID/hints", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.updateChallengeHintCosts)
		manage.GET("hint-unlocks", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventAttemptsRead), nil), h.requireRead, h.listHintUnlocks)
		manage.GET("exercises/:exerciseID/challenges", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksRead).WithData(authz.EventFlagsRead), nil), h.requireRead, h.listEventChallenges)
		manage.GET("exercises/:exerciseID/team-copies", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksRead).WithData(authz.EventFlagsRead), nil), h.requireRead, h.getTeamCopies)
		manage.POST("exercises/:exerciseID/team-copies/sync", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.syncTeamCopies)
		manage.PUT("exercises/:exerciseID/challenges/:challengeID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.updateEventChallenge)
		manage.PUT("exercises/:exerciseID/challenges/scoring", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.bulkUpdateChallengeScoring)
		manage.PUT("exercises/:exerciseID/challenges/:challengeID/relations", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.updateEventChallengeRelations)
		manage.PUT("exercises/:exerciseID/challenges/order", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.reorderEventChallenges)
		manage.PUT("exercises/:exerciseID/visibility", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.setEventExerciseVisibility)
		manage.PUT("exercises/:exerciseID/stage", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.setEventExerciseStage)
		manage.GET("stages", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventRead), nil), h.requireRead, h.listEventStages)
		manage.POST("stages", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.createEventStage)
		manage.PUT("stages/:stageID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.updateEventStage)
		manage.DELETE("stages/:stageID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksDelete), nil), h.requireManage, h.deleteEventStage)
		manage.PUT("challenge-order", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.reorderGroupChallenges)
		manage.GET("challenge-groups", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksList), nil), h.requireRead, h.listChallengeGroups)
		manage.POST("challenge-groups", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.createChallengeGroup)
		manage.PUT("challenge-groups/order", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.reorderChallengeGroups)
		manage.PUT("challenge-groups/:groupID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksUpdate), nil), h.requireManage, h.updateChallengeGroup)
		manage.DELETE("challenge-groups/:groupID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventTasksDelete), nil), h.requireManage, h.deleteChallengeGroup)
		manage.POST("participants/:userID/approve", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsUpdate), nil), h.requireManage, h.approveParticipant)
		manage.POST("participants/:userID/reject", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsDelete), nil), h.requireManage, h.rejectParticipant)
		manage.PUT("participants/:userID/visibility", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventParticipantsUpdate), nil), h.requireManage, h.setIndividualParticipantVisibility)
		// Team stands: moderators only; participants never deploy or reconcile.
		manage.GET("labs", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsRead), nil), h.requireRead, h.getStands)
		manage.PUT("labs/settings", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsUpdate), nil), h.requireManage, h.updateStandSettings)
		manage.GET("labs/moderators/challenges", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsModeratorTeamUse), nil), h.requireManage, h.listModeratorsChallenges)
		manage.GET("labs/moderators/challenges/:challengeID/lab", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsModeratorTeamUse), nil), h.requireManage, h.moderatorsChallengeLab)
		manage.POST("labs/moderators/challenges/:challengeID/lab/link", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsModeratorTeamUse), nil), h.requireManage, h.moderatorsLabLink)
		manage.GET("labs/moderators/vpn/status", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsModeratorTeamUse), nil), h.requireManage, h.moderatorsVPNProbeStatus)
		manage.GET("labs/moderators/vpn", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsModeratorTeamUse), nil), h.requireManage, h.moderatorsVPNConfig)
		// The moderators board works without infrastructure (the team exists
		// on every event); owner and moderators only, like the VPN route.
		manage.GET("labs/moderators/board", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsModeratorTeamUse), nil), h.requireManage, h.moderatorsBoard)
		manage.GET("labs/moderators/team", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsModeratorTeamUse), nil), h.requireManage, h.moderatorsTeam)
		manage.POST("labs/moderators/challenges/:challengeID/submit", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsModeratorTeamUse), nil), h.requireManage, middleware.ReceivedAfterBody, h.moderatorsSubmit)
		manage.GET("labs/moderators/challenges/:challengeID/solves", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsModeratorTeamUse), nil), h.requireManage, h.moderatorsSolves)
		manage.GET("labs/moderators/challenges/:challengeID/files/:fileID", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsModeratorTeamUse), nil), h.requireManage, h.moderatorsChallengeFile)
		manage.POST("labs/:teamID/recreate", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsUpdate), nil), h.requireManage, h.recreateStand)
		// Live state of one team stand (launch queue, devices, snapshots, image warnings) and the
		// organizer actions on one device of a team Lab.
		manage.GET("labs/:teamID/detail", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsRead), nil), h.requireRead, h.getStandDetail)
		manage.POST("labs/:teamID/challenges/:challengeID/devices/:device/reset", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsUpdate), nil), h.requireManage, h.resetStandDevice)
		manage.POST("labs/:teamID/challenges/:challengeID/devices/:device/rescue", h.prot.Route(authz.AnyOf(authz.SourceEventParam("id"), authz.EventLabsUpdate), nil), h.requireManage, h.rescueStandDevice)
	}
}

// getResourcePlan godoc
// @Summary Resource plan of the event: tasks, group overhead and total
// @Description What the event reserves. Per attached task its totals (CPU, memory, devices; the least and the most over its variants) and what planning reserves (the largest variant, the pinned one for a fixed variant); the group overhead as a separate line (the VPN sized by the event's maximum team size and the gateway sized by the group's internet labs, with the laboratories' formula); the per-team sum and the total for the teams. Never names a laboratory.
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Success 200 {object} response.Response{data=eventResourcePlanResponse}
// @Router /events/{id}/manage/resource-plan [get]
func (h *Handler) getResourcePlan(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	plan, err := h.useCase.GetResourcePlan(ctx, eventID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toResourcePlanResponse(plan))
}

// listPublishedExercisesForEvent godoc
// @Summary List published catalog choices available to this event manager
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Param search query string false "name or description substring"
// @Param infrastructure query string false "yes or no: only exercises with or without a lab topology"
// @Param tags query []string false "keep exercises with any of these tags (union); combined with the other filters by AND" collectionFormat(multi)
// @Param difficulty query []string false "keep exercises whose rounded average difficulty is any of these levels (elementary, trivial, easy, medium, hard, insane; none: no difficulty)" collectionFormat(multi)
// @Param attached query string false "yes or no: only exercises the event already uses (or does not)"
// @Success 200 {object} response.Response{data=[]publishedExerciseChoiceResponse}
// @Failure 400 {object} response.Response
// @Router /events/{id}/manage/exercise-catalog [get]
func (h *Handler) listPublishedExercisesForEvent(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	difficulties := ctx.QueryArray("difficulty")
	for _, value := range difficulties {
		if !eventUseCase.ValidCatalogDifficulty(value) {
			response.AbortWithBadRequest(ctx, fmt.Errorf("unknown difficulty %q", value))
			return
		}
	}
	items, err := h.useCase.ListPublishedExercisesForEvent(ctx, eventID, eventUseCase.EventCatalogFilter{Search: ctx.Query("search"),
		Infrastructure: ctx.Query("infrastructure"), Tags: ctx.QueryArray("tags"), Difficulties: difficulties, Attached: ctx.Query("attached")})
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	out := make([]publishedExerciseChoiceResponse, 0, len(items))
	for _, item := range items {
		tags := item.Tags
		if tags == nil {
			tags = []string{}
		}
		out = append(out, publishedExerciseChoiceResponse{ID: item.ID, Name: item.Name, Description: item.Description, PublishedVersionID: item.PublishedVersionID,
			Tags: tags, Scope: item.Scope, Infrastructure: item.Infrastructure, UsesConsole: item.UsesConsole, Attached: item.Attached,
			Resources: rangeResponse(item.Resources), ResourceHeavy: item.ResourceHeavy,
			AvgDifficulty: item.AvgDifficulty, TaskCount: item.TaskCount, TaskNames: nonNilStrings(item.TaskNames),
			MatchedCount: item.MatchedCount, AvailableCount: item.AvailableCount})
	}
	response.AbortWithData(ctx, out)
}

// listEventCatalogTags godoc
// @Summary List tags of the exercises this event may attach (tag filter suggestions)
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Param prefix query string false "tag prefix (case-insensitive, literal); empty returns the most used tags"
// @Param limit query int false "max tags (default 50, max 200)"
// @Success 200 {object} response.Response{data=[]eventCatalogTagResponse}
// @Failure 400 {object} response.Response
// @Router /events/{id}/manage/exercise-catalog/tags [get]
func (h *Handler) listEventCatalogTags(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	limit := 0
	if raw := ctx.Query("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			response.AbortWithBadRequest(ctx, fmt.Errorf("limit must be a positive integer"))
			return
		}
		limit = value
	}
	items, err := h.useCase.ListEventCatalogTags(ctx, eventID, ctx.Query("prefix"), limit)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	out := make([]eventCatalogTagResponse, 0, len(items))
	for _, item := range items {
		out = append(out, eventCatalogTagResponse{Tag: item.Tag, ExerciseCount: item.ExerciseCount})
	}
	response.AbortWithData(ctx, out)
}

// getPublishedExercisePreviewForEvent returns a safe catalog summary for an
// event manager before attachment, without flags or infrastructure details.
func (h *Handler) getPublishedExercisePreviewForEvent(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	versionID, err := uuid.FromString(ctx.Param("versionID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	variant := 0
	if raw := ctx.Query("variant"); raw != "" {
		if variant, err = strconv.Atoi(raw); err != nil {
			response.AbortWithBadRequest(ctx, err)
			return
		}
	}
	preview, err := h.useCase.GetPublishedExercisePreviewForEvent(ctx, eventID, versionID, variant)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	tasks := make([]publishedExerciseTaskPreviewResponse, 0, len(preview.Tasks))
	for _, task := range preview.Tasks {
		tasks = append(tasks, publishedExerciseTaskPreviewResponse{Name: task.Name, Difficulty: string(task.Difficulty), HintCount: task.HintCount})
	}
	response.AbortWithData(ctx, publishedExercisePreviewResponse{ID: preview.ID, Name: preview.Name, Description: preview.Description, VersionID: preview.VersionID, VariantCount: preview.VariantCount, Variant: preview.Variant, Tasks: tasks})
}

// listEventExercises godoc
// @Summary List published exercise versions attached to an event
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Success 200 {object} response.Response{data=[]eventExerciseResponse}
// @Router /events/{id}/manage/exercises [get]
func (h *Handler) listEventExercises(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	items, err := h.useCase.ListEventExercises(ctx, id)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	out := make([]eventExerciseResponse, 0, len(items))
	for _, item := range items {
		out = append(out, toEventExerciseResponse(item))
	}
	response.AbortWithData(ctx, out)
}

// attachExercise godoc
// @Summary Attach a published exercise version and materialize its board tasks
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param body body attachExerciseRequest true "published exercise version"
// @Success 200 {object} response.Response{data=eventExerciseResponse}
// @Router /events/{id}/manage/exercises [post]
func (h *Handler) attachExercise(ctx *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	var req attachExerciseRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	value, err := h.useCase.AttachExercise(ctx, id, req.toInput(), claims.UserID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toEventExerciseResponse(value))
}

// replaceEventExercise godoc
// @Summary Create a corrected event-local revision from a published version
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param exerciseID path string true "event exercise attachment ID"
// @Param body body replaceEventExerciseRequest true "corrected published exercise version; RecreateStands confirms recreating the Labs of a running stage (409 71813 lists the teams otherwise)"
// @Success 200 {object} response.Response{data=eventExerciseResponse}
// @Router /events/{id}/manage/exercises/{exerciseID}/replace [post]
func (h *Handler) replaceEventExercise(ctx *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	exerciseID, err := uuid.FromString(ctx.Param("exerciseID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	var req replaceEventExerciseRequest
	if err = ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	value, err := h.useCase.ReplaceEventExercise(ctx, id, exerciseID, req.toInput(), claims.UserID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toEventExerciseResponse(value))
}

// listEventChallenges godoc
// @Summary List the materialized board challenges for an event bundle revision
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Param exerciseID path string true "event exercise attachment ID"
// @Success 200 {object} response.Response{data=[]eventChallengeResponse}
// @Router /events/{id}/manage/exercises/{exerciseID}/challenges [get]
func (h *Handler) listEventChallenges(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	exerciseID, err := uuid.FromString(ctx.Param("exerciseID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	items, err := h.useCase.ListEventChallenges(ctx, eventID, exerciseID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	out := make([]eventChallengeResponse, 0, len(items))
	for _, item := range items {
		out = append(out, toEventChallengeResponse(item))
	}
	response.AbortWithData(ctx, out)
}

// updateEventChallenge godoc
// @Summary Configure an active event board challenge
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param exerciseID path string true "event exercise attachment ID"
// @Param challengeID path string true "event challenge ID"
// @Param body body updateEventChallengeRequest true "board challenge settings"
// @Success 200 {object} response.Response{data=eventChallengeResponse}
// @Router /events/{id}/manage/exercises/{exerciseID}/challenges/{challengeID} [put]
func (h *Handler) updateEventChallenge(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	exerciseID, err := uuid.FromString(ctx.Param("exerciseID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	challengeID, err := uuid.FromString(ctx.Param("challengeID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	var req updateEventChallengeRequest
	if err = ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	value, err := h.useCase.UpdateEventChallenge(ctx, eventID, exerciseID, challengeID, req.toInput())
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toEventChallengeResponse(value))
}

// updateEventChallengeRelations godoc
// @Summary Set a challenge group and prerequisites for an active board task
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param exerciseID path string true "event exercise attachment ID"
// @Param challengeID path string true "event challenge ID"
// @Param body body updateEventChallengeRelationsRequest true "challenge relations"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/exercises/{exerciseID}/challenges/{challengeID}/relations [put]
func (h *Handler) updateEventChallengeRelations(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	exerciseID, err := uuid.FromString(ctx.Param("exerciseID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	challengeID, err := uuid.FromString(ctx.Param("challengeID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	var req updateEventChallengeRelationsRequest
	if err = ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	if err = h.useCase.UpdateEventChallengeRelations(ctx, eventID, exerciseID, challengeID, req.toInput()); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, nil)
}

// reorderEventChallenges godoc
// @Summary Replace the display order of all challenges in an active bundle
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param exerciseID path string true "event exercise attachment ID"
// @Param body body reorderEventChallengesRequest true "complete ordered challenge IDs"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/exercises/{exerciseID}/challenges/order [put]
func (h *Handler) reorderEventChallenges(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	exerciseID, err := uuid.FromString(ctx.Param("exerciseID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	var req reorderEventChallengesRequest
	if err = ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	if err = h.useCase.ReorderEventChallenges(ctx, eventID, exerciseID, req.toInput()); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, nil)
}

// reorderGroupChallenges godoc
// @Summary Replace the board order of every challenge in one group (across sets)
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param body body reorderGroupChallengesRequest true "group (null = no group) and its complete ordered challenge IDs"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/challenge-order [put]
func (h *Handler) reorderGroupChallenges(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	var req reorderGroupChallengesRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	if err := h.useCase.ReorderGroupChallenges(ctx, eventID, req.toInput()); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, nil)
}

// setEventExerciseVisibility godoc
// @Summary Show or hide every task of one set on the participant board (a set is all-or-nothing)
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param exerciseID path string true "event exercise attachment ID"
// @Param body body setEventExerciseVisibilityRequest true "visibility"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/exercises/{exerciseID}/visibility [put]
func (h *Handler) setEventExerciseVisibility(ctx *gin.Context) {
	eventID, exerciseID, _, ok := parseEventExerciseParams(ctx)
	if !ok {
		return
	}
	var req setEventExerciseVisibilityRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	if err := h.useCase.SetEventExerciseVisibility(ctx, eventID, exerciseID, req.Published); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithSuccess(ctx)
}

// listChallengeGroups godoc
// @Summary List event-local challenge groups
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Success 200 {object} response.Response{data=[]challengeGroupResponse}
// @Router /events/{id}/manage/challenge-groups [get]
func (h *Handler) listChallengeGroups(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	groups, err := h.useCase.ListChallengeGroups(ctx, eventID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	out := make([]challengeGroupResponse, 0, len(groups))
	for _, group := range groups {
		out = append(out, toChallengeGroupResponse(group))
	}
	response.AbortWithData(ctx, out)
}

// createChallengeGroup godoc
// @Summary Create an event-local challenge group
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param body body createChallengeGroupRequest true "challenge group"
// @Success 200 {object} response.Response{data=challengeGroupResponse}
// @Router /events/{id}/manage/challenge-groups [post]
func (h *Handler) createChallengeGroup(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	var req createChallengeGroupRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	group, err := h.useCase.CreateChallengeGroup(ctx, eventID, req.toInput())
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toChallengeGroupResponse(group))
}

// reorderChallengeGroups godoc
// @Summary Replace the display order of all event-local challenge groups
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param body body reorderChallengeGroupsRequest true "complete ordered group IDs"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/challenge-groups/order [put]
func (h *Handler) reorderChallengeGroups(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	var req reorderChallengeGroupsRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	if err := h.useCase.ReorderChallengeGroups(ctx, eventID, req.toInput()); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, nil)
}

// updateChallengeGroup godoc
// @Summary Rename or move an event-local challenge group
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param groupID path string true "challenge group ID"
// @Param body body updateChallengeGroupRequest true "challenge group"
// @Success 200 {object} response.Response{data=challengeGroupResponse}
// @Router /events/{id}/manage/challenge-groups/{groupID} [put]
func (h *Handler) updateChallengeGroup(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	groupID, err := uuid.FromString(ctx.Param("groupID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	var req updateChallengeGroupRequest
	if err = ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	group, err := h.useCase.UpdateChallengeGroup(ctx, eventID, groupID, req.toInput())
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toChallengeGroupResponse(group))
}

// deleteChallengeGroup godoc
// @Summary Delete an event-local challenge group
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Param groupID path string true "challenge group ID"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/challenge-groups/{groupID} [delete]
func (h *Handler) deleteChallengeGroup(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	groupID, err := uuid.FromString(ctx.Param("groupID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	if err = h.useCase.DeleteChallengeGroup(ctx, eventID, groupID); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, nil)
}

// listTeams godoc
// @Summary List teams in an event
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Param search query string false "team name search"
// @Param admission query string false "admitted | notAdmitted"
// @Param filters query string false "JSON array of filters [{Key, Op: contains|any|bool|present|range, Value, Values, Type, From, To}]; Key is a form field or a column (@name, @captain, @captainPending, @members, @status, @created, @pending)"
// @Param page query int false "offset mode: page number (enables sortBy/sortDir and returns an offset page)"
// @Param sortBy query string false "offset mode: column key or form field key"
// @Param sortDir query string false "offset mode: asc | desc"
// @Param cursor query string false "last team ID"
// @Param pageSize query int false "page size"
// @Success 200 {object} response.Response{data=pagination.CursorPage[teamResponse]}
// @Router /events/{id}/manage/teams [get]
func (h *Handler) listTeams(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	page, err := utils.GetCursorPaginationParams(ctx)
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	search, err := listSearch(ctx)
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	var admitted *bool
	switch ctx.Query("admission") {
	case "":
	case "admitted":
		admitted = new(bool)
		*admitted = true
	case "notAdmitted":
		admitted = new(bool)
	default:
		response.AbortWithBadRequest(ctx, errors.New("invalid admission filter"))
		return
	}
	fields, err := eventUseCase.ParseAnswerFilters(ctx.Query("filters"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	private, ok := h.seesPersonalData(ctx, id)
	if !ok {
		return
	}
	if ctx.Query("page") != "" {
		h.listTeamsTable(ctx, id, search, fields, private)
		return
	}
	res, err := h.useCase.ListTeams(ctx, eventUseCase.ListTeamsFilter{EventID: id, Search: search, Admitted: admitted, Fields: fields, Cursor: page.Cursor, PageSize: page.PageSize})
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	items := make([]teamResponse, 0, len(res.Teams))
	for _, team := range res.Teams {
		items = append(items, toTeamResponse(team))
	}
	maskTeamEmails(private, items)
	response.AbortWithData(ctx, pagination.NewCursorPage(items, res.HasMore, res.NextCursor, res.Total))
}

// getLifecycle godoc
// @Summary  Get an event's lifecycle configuration
// @Tags     events
// @Produce  json
// @Param    id  path  string  true  "event ID"
// @Success  200  {object}  response.Response{data=lifecycleResponse}
// @Failure  400  {object}  response.Response
// @Router   /events/{id}/manage/lifecycle [get]
//
// Its preceding requireManage middleware authorizes the caller for exactly
// this :id.
func (h *Handler) getLifecycle(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	v, err := h.useCase.GetEventLifecycle(ctx, id)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toLifecycleResponse(v))
}

// updateLifecycle godoc
// @Summary  Update an event's lifecycle configuration
// @Tags     events
// @Accept   json
// @Produce  json
// @Param    id    path  string                  true  "event ID"
// @Param    body  body  updateLifecycleRequest  true  "lifecycle fields"
// @Success  200  {object}  response.Response{data=lifecycleResponse}
// @Failure  400  {object}  response.Response
// @Router   /events/{id}/manage/lifecycle [put]
func (h *Handler) updateLifecycle(ctx *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	var req updateLifecycleRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	v, err := h.useCase.UpdateEventLifecycle(ctx, id, req.toInput(), claims.UserID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toLifecycleResponse(v))
}

func (h *Handler) getParticipantForm(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	v, err := h.useCase.GetParticipantForm(ctx, id)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toParticipantFormResponse(v))
}

func (h *Handler) configureParticipantForm(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	var req configureParticipantFormRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	v, err := h.useCase.ConfigureParticipantForm(ctx, id, req.toInput())
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toParticipantFormResponse(v))
}

func (h *Handler) listParticipantFormAnswers(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	values, err := h.useCase.ListParticipantFormAnswers(ctx, id)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	private, ok := h.seesPersonalData(ctx, id)
	if !ok {
		return
	}
	out := make([]participantFormAnswerResponse, 0, len(values))
	for _, value := range values {
		item := toParticipantFormAnswerResponse(value)
		if !private {
			item.Email = dispatchModel.MaskEmail(item.Email)
		}
		out = append(out, item)
	}
	response.AbortWithData(ctx, out)
}

// listForms godoc
// @Summary List event forms
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/forms [get]
func (h *Handler) listForms(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	values, err := h.useCase.ListEventForms(ctx, id)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, values)
}

// createForm godoc
// @Summary Create an event form
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param body body eventFormSwaggerRequest true "form"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/forms [post]
func (h *Handler) createForm(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	var req createEventFormRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	value, err := h.useCase.CreateEventForm(ctx, id, req.toInput())
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, value)
}

// getForm godoc
// @Summary Get the current manager-facing event form version
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Param formID path string true "form ID"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/forms/{formID} [get]
func (h *Handler) getForm(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	formID, err := uuid.FromString(ctx.Param("formID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	value, err := h.useCase.GetEventForm(ctx, id, formID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, value)
}

// updateForm godoc
// @Summary Publish a new immutable version of an event form
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param formID path string true "form ID"
// @Param body body eventFormSwaggerRequest true "form"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/forms/{formID} [put]
func (h *Handler) updateForm(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	formID, err := uuid.FromString(ctx.Param("formID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	var req createEventFormRequest
	if err = ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	value, err := h.useCase.UpdateEventForm(ctx, id, formID, req.toInput())
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, value)
}

// listFormAnswers godoc
// @Summary List individual answers for an event form
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Param formID path string true "form ID"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/forms/{formID}/answers [get]
func (h *Handler) listFormAnswers(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	formID, err := uuid.FromString(ctx.Param("formID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	values, err := h.useCase.ListEventFormAnswers(ctx, id, formID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	private, ok := h.seesPersonalData(ctx, id)
	if !ok {
		return
	}
	if !private {
		for i := range values {
			values[i].Email = dispatchModel.MaskEmail(values[i].Email)
		}
	}
	response.AbortWithData(ctx, values)
}

// listFormDeliveries godoc
// @Summary List individual deliveries for an event form
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Param formID path string true "form ID"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/forms/{formID}/deliveries [get]
func (h *Handler) listFormDeliveries(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	formID, err := uuid.FromString(ctx.Param("formID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	values, err := h.useCase.ListEventFormDeliveries(ctx, id, formID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, values)
}

// assignForm godoc
// @Summary Create an event form delivery assignment
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param formID path string true "form ID"
// @Param body body eventFormAssignmentSwaggerRequest true "assignment"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/forms/{formID}/deliveries [post]
func (h *Handler) assignForm(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	formID, err := uuid.FromString(ctx.Param("formID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	var req assignEventFormRequest
	if err = ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	if err = h.useCase.AssignEventForm(ctx, id, formID, req.toInput()); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, gin.H{"ok": true})
}

// getScoringProfile godoc
// @Summary Get the event scoring profile
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Success 200 {object} response.Response{data=scoringProfileResponse}
// @Router /events/{id}/manage/scoring [get]
func (h *Handler) getScoringProfile(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	v, err := h.useCase.GetEventScoringProfile(ctx, id)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toScoringProfileResponse(v))
}

// updateScoringProfile godoc
// @Summary Update the event default scoring profile
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param body body updateEventScoringProfileRequest true "complete scoring profile"
// @Success 200 {object} response.Response{data=scoringProfileResponse}
// @Router /events/{id}/manage/scoring [put]
func (h *Handler) updateScoringProfile(ctx *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	var req updateEventScoringProfileRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	v, err := h.useCase.UpdateEventScoringProfile(ctx, id, req.toInput(), claims.UserID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toScoringProfileResponse(v))
}

// bulkUpdateChallengeScoring godoc
// @Summary Set or clear a scoring override for selected active board challenges
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param exerciseID path string true "event exercise attachment ID"
// @Param body body bulkUpdateChallengeScoringRequest true "selected challenge IDs and optional complete override"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/exercises/{exerciseID}/challenges/scoring [put]
func (h *Handler) bulkUpdateChallengeScoring(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	exerciseID, err := uuid.FromString(ctx.Param("exerciseID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	var req bulkUpdateChallengeScoringRequest
	if err = ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	in := eventUseCase.BulkUpdateChallengeScoringInput{ChallengeIDs: req.ChallengeIDs}
	if req.Override != nil {
		profile := req.Override.profile()
		in.Override = &profile
	}
	if err = h.useCase.BulkUpdateChallengeScoring(ctx, eventID, exerciseID, in); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, gin.H{"updated": len(req.ChallengeIDs)})
}

// keyedManage is the optional port of a use case that decides a manage check by a named key (RequireManageEventFor).
type keyedManage interface {
	RequireManageEventFor(ctx context.Context, eventID, userID uuid.UUID, key authz.Key) error
}

// requireManageFor is RequireManageEvent for a decision that needs a more specific key than the route's.
func (h *Handler) requireManageFor(ctx context.Context, eventID, userID uuid.UUID, key authz.Key) error {
	if k, ok := h.useCase.(keyedManage); ok {
		return k.RequireManageEventFor(ctx, eventID, userID, key)
	}
	return h.useCase.RequireManageEvent(ctx, eventID, userID)
}

func (h *Handler) requireManage(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	if err := h.useCase.RequireManageEvent(ctx, id, claims.UserID); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	middleware.RequireEventWritable(ctx, h.useCase, id)
}

// requireWritableEvent guards the admin routes that write an event's settings: an archived event stays read-only.
func (h *Handler) requireWritableEvent(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	middleware.RequireEventWritable(ctx, h.useCase, id)
}

// requireExport admits the staff who may take the event's data out of the system (CSV exports): the owner, write
// moderators and platform admins (events.write), the same set as the analytics exports. A viewer (observer) and an
// admin viewer read the same data on the screen only. Unlike requireManage, an archived event still exports.
func (h *Handler) requireExport(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	if err := h.canExport(ctx, id, claims); err != nil {
		response.AbortWithError(ctx, err)
	}
}

func (h *Handler) canExport(ctx *gin.Context, eventID uuid.UUID, claims rbac.Claims) error {
	return h.exportAccess(ctx, eventID, claims)
}

// exportAccess is the export rule: owner, write moderators and platform admins (events.write) today; the key
// event.export under AUTHZ_MODE keys. The route's declaration does not answer it (it is asked on routes declared with
// other keys too, for the CanExport flag).
func (h *Handler) exportAccess(ctx *gin.Context, eventID uuid.UUID, claims rbac.Claims) error {
	allowed, err := authz.Decide(ctx.Request.Context(), "event.canExport", func() (bool, error) {
		if claims.Role.HasPermission(rbac.PermEventsWrite) {
			return true, nil
		}
		err := h.useCase.RequireManageEvent(ctx, eventID, claims.UserID)
		if err != nil && !errors.Is(err, eventManagerModel.ErrEventManagementForbidden.Err()) {
			return false, err
		}
		return err == nil, nil
	}, func(k authz.Holds) (bool, error) { return k.Event(authz.EventExport, eventID) })
	if err != nil {
		return err
	}
	if !allowed {
		return eventManagerModel.ErrEventManagementForbidden.Err()
	}
	return nil
}

func (h *Handler) requireRead(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	if err := h.useCase.RequireReadEvent(ctx, id, claims.UserID); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
}

// getManagementAccess reports write capability for this event only. The read
// middleware has already hidden missing memberships behind a 403 response.
func (h *Handler) getManagementAccess(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	err := h.useCase.RequireManageEvent(ctx, id, claims.UserID)
	if err != nil && !errors.Is(err, eventManagerModel.ErrEventManagementForbidden.Err()) {
		response.AbortWithError(ctx, err)
		return
	}
	// InfrastructureAllowed (the admin's creation-time decision) lets the
	// manager shell show Stands without widening the public event info.
	event, getErr := h.useCase.GetEvent(ctx, id)
	if getErr != nil {
		response.AbortWithError(ctx, getErr)
		return
	}
	// CanExport: the CSV exports and report downloads, the same rule as requireExport and the analytics export level.
	exportErr := h.exportAccess(ctx, id, claims)
	if exportErr != nil && !errors.Is(exportErr, eventManagerModel.ErrEventManagementForbidden.Err()) {
		response.AbortWithError(ctx, exportErr)
		return
	}
	response.AbortWithData(ctx, gin.H{"CanManage": err == nil, "CanExport": exportErr == nil, "InfrastructureAllowed": event.InfrastructureAllowed})
}

// list godoc
// @Summary  List platform events (cursor page)
// @Tags     events
// @Produce  json
// @Param    search    query  string  false  "tag/name substring"
// @Param    cursor    query  string  false  "id of the last row of the previous page"
// @Param    pageSize  query  int     false  "page size"
// @Success  200  {object}  response.Response{data=pagination.CursorPage[eventResponse]}
// @Failure  400  {object}  response.Response
// @Router   /events [get]
func (h *Handler) list(ctx *gin.Context) {
	if ctx.Query("page") != "" {
		page, err := utils.GetOffsetPaginationParams(ctx)
		if err != nil {
			response.AbortWithBadRequest(ctx, err)
			return
		}
		filter := eventUseCase.ListEventsFilter{
			Search: ctx.Query("search"), Status: ctx.Query("status"), Page: page.Page, PageSize: page.PageSize,
			SortBy: ctx.Query("sortBy"), SortDir: ctx.Query("sortDir"),
		}
		if err = parseEventListFilters(ctx, &filter); err != nil {
			response.AbortWithBadRequest(ctx, err)
			return
		}
		res, err := h.useCase.ListEvents(ctx, filter)
		if err != nil {
			response.AbortWithError(ctx, err)
			return
		}
		items := make([]eventResponse, 0, len(res.Events))
		for _, e := range res.Events {
			items = append(items, toResponse(e))
		}
		response.AbortWithData(ctx, pagination.NewOffsetPage(items, res.Total, page.Page, page.PageSize))
		return
	}
	page, err := utils.GetCursorPaginationParams(ctx)
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	res, err := h.useCase.ListEvents(ctx, eventUseCase.ListEventsFilter{
		Search:   ctx.Query("search"),
		Cursor:   page.Cursor,
		PageSize: page.PageSize,
	})
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	items := make([]eventResponse, 0, len(res.Events))
	for _, e := range res.Events {
		items = append(items, toResponse(e))
	}
	out := pagination.NewCursorPage(items, res.HasMore, res.NextCursor, res.Total)
	response.AbortWithData(ctx, out)
}

// create godoc
// @Summary  Create a platform event
// @Tags     events
// @Accept   json
// @Produce  json
// @Param    body  body  createEventRequest  true  "event fields"
// @Success  200  {object}  response.Response{data=eventResponse}
// @Failure  400  {object}  response.Response
// @Router   /events [post]
func (h *Handler) create(ctx *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	var req createEventRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	input := eventUseCase.CreateEventInput{
		Tag: req.Tag, Name: req.Name, AvailableFrom: req.AvailableFrom, ArchiveAt: nullableRequestTime(req.ArchiveAt), CreatedBy: claims.UserID,
		InfrastructureAllowed: req.InfrastructureAllowed,
	}
	if req.CopyFromEventID != nil {
		input.CopyFromEventID = *req.CopyFromEventID
	}
	v, err := h.useCase.CreateEvent(ctx, input)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toResponse(v))
}

// get godoc
// @Summary  Get one platform event
// @Tags     events
// @Produce  json
// @Param    id  path  string  true  "event ID"
// @Success  200  {object}  response.Response{data=eventResponse}
// @Failure  400  {object}  response.Response
// @Router   /events/{id} [get]
func (h *Handler) get(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	v, err := h.useCase.GetEvent(ctx, id)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toResponse(v))
}

// update godoc
// @Summary  Update a platform event (tag/name/window)
// @Tags     events
// @Accept   json
// @Produce  json
// @Param    id    path  string              true  "event ID"
// @Param    body  body  updateEventRequest  true  "event fields"
// @Success  200  {object}  response.Response{data=eventResponse}
// @Failure  400  {object}  response.Response
// @Router   /events/{id} [put]
func (h *Handler) update(ctx *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	var req updateEventRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	before, _ := h.useCase.GetEvent(ctx, id) // only to record what changes
	v, err := h.useCase.UpdateEvent(ctx, id, eventUseCase.UpdateEventInput{
		Tag: req.Tag, Name: req.Name, AvailableFrom: req.AvailableFrom, ArchiveAt: nullableRequestTime(req.ArchiveAt),
	}, claims.UserID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	audit.SetChanges(
		ctx,
		adminAuditUseCase.Diff(
			eventEditableFields(before),
			eventEditableFields(v),
			"Tag",
			"Name",
			"AvailableFrom",
			"ArchiveAt",
		),
	)
	response.AbortWithData(ctx, toResponse(v))
}

// setInfrastructure godoc
// @Summary  Allow or forbid infrastructure challenges (only before publication)
// @Tags     events
// @Accept   json
// @Produce  json
// @Param    id    path  string                   true  "event ID"
// @Param    body  body  setInfrastructureRequest  true  "flag"
// @Success  200  {object}  response.Response{data=eventResponse}
// @Failure  409  {object}  response.Response
// @Router   /events/{id}/infrastructure [put]
func (h *Handler) setInfrastructure(ctx *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	var req setInfrastructureRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	v, err := h.useCase.SetEventInfrastructure(ctx, id, req.InfrastructureAllowed, claims.UserID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toResponse(v))
}

// archive godoc
// @Summary  Archive a platform event (collapse the window end to now)
// @Tags     events
// @Produce  json
// @Param    id  path  string  true  "event ID"
// @Success  200  {object}  response.Response{data=eventResponse}
// @Failure  400  {object}  response.Response
// @Router   /events/{id}/archive [post]
func (h *Handler) archive(ctx *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	v, err := h.useCase.ArchiveEvent(ctx, id, claims.UserID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toResponse(v))
}

// delete godoc
// @Summary  Delete a platform event
// @Tags     events
// @Produce  json
// @Param    id  path  string  true  "event ID"
// @Success  200  {object}  response.Response
// @Failure  400  {object}  response.Response
// @Router   /events/{id} [delete]
func (h *Handler) delete(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	if err := h.useCase.DeleteEvent(ctx, id); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithSuccess(ctx)
}

// getConfig godoc
// @Summary  Get an event's config
// @Tags     events
// @Produce  json
// @Param    id  path  string  true  "event ID"
// @Success  200  {object}  response.Response{data=configResponse}
// @Failure  400  {object}  response.Response
// @Router   /events/{id}/config [get]
func (h *Handler) getConfig(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	v, err := h.useCase.GetEventConfig(ctx, id)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	out, ok := h.configResponse(ctx, id, v)
	if !ok {
		return
	}
	response.AbortWithData(ctx, out)
}

// updateConfig godoc
// @Summary  Update an event's config
// @Tags     events
// @Accept   json
// @Produce  json
// @Param    id    path  string               true  "event ID"
// @Param    body  body  updateConfigRequest  true  "config fields"
// @Success  200  {object}  response.Response{data=configResponse}
// @Failure  400  {object}  response.Response
// @Router   /events/{id}/config [put]
func (h *Handler) updateConfig(ctx *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	var req updateConfigRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	v, err := h.useCase.UpdateEventConfig(ctx, id, req.toInput(), claims.UserID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	out, ok := h.configResponse(ctx, id, v)
	if !ok {
		return
	}
	response.AbortWithData(ctx, out)
}

// updateTheme godoc
// @Summary Update an event's brand and optional accent
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param body body updateThemeRequest true "theme inputs"
// @Success 200 {object} response.Response{data=configResponse}
// @Router /events/{id}/theme [put]
func (h *Handler) updateTheme(ctx *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	var req updateThemeRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	v, err := h.useCase.UpdateEventTheme(ctx, id, req.Brand, req.Accent, claims.UserID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	out, ok := h.configResponse(ctx, id, v)
	if !ok {
		return
	}
	response.AbortWithData(ctx, out)
}

// listParticipants godoc
// @Summary  List an event's participants (cursor page)
// @Tags     events
// @Produce  json
// @Param    id        path   string  true   "event ID"
// @Param    status    query  int     false  "participant status filter"
// @Param    search    query  string  false  "name, email or pseudonym search"
// @Param    filters   query  string  false  "JSON array of filters [{Key, Op: contains|any|bool|present|range, Value, Values, Type, From, To}]; Key is a form field or a column (@name, @email, @pseudonym, @status, @invitation, @team, @date)"
// @Param    page      query  int     false  "offset mode: page number (enables sortBy/sortDir and returns an offset page)"
// @Param    sortBy    query  string  false  "offset mode: column key or form field key"
// @Param    sortDir   query  string  false  "offset mode: asc | desc"
// @Param    cursor    query  string  false  "id of the last row of the previous page"
// @Param    pageSize  query  int     false  "page size"
// @Success  200  {object}  response.Response{data=pagination.CursorPage[participantResponse]}
// @Failure  400  {object}  response.Response
// @Router   /events/{id}/participants [get]
func (h *Handler) listParticipants(ctx *gin.Context) {
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	page, err := utils.GetCursorPaginationParams(ctx)
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	var status *participantModel.Status
	if raw := ctx.Query("status"); raw != "" {
		st, sErr := parseStatusParam(raw)
		if sErr != nil {
			response.AbortWithBadRequest(ctx, sErr)
			return
		}
		status = st
	}
	kind := participantRepo.Kind(ctx.Query("kind"))
	search, err := listSearch(ctx)
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	fields, err := eventUseCase.ParseAnswerFilters(ctx.Query("filters"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	private, ok := h.seesPersonalData(ctx, id)
	if !ok {
		return
	}
	if ctx.Query("page") != "" {
		h.listParticipantsTable(ctx, id, status, kind, search, fields, private)
		return
	}
	res, err := h.useCase.ListParticipants(ctx, eventUseCase.ListParticipantsFilter{
		EventID:    id,
		Status:     status,
		Kind:       kind,
		Search:     search,
		Fields:     fields,
		Cursor:     page.Cursor,
		PageSize:   page.PageSize,
		HideEmails: !private,
	})
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	items := make([]participantResponse, 0, len(res.Participants))
	for _, p := range res.Participants {
		items = append(items, toParticipantResponse(p))
	}
	maskParticipantEmails(private, items)
	response.AbortWithData(ctx, participantsPageResponse{
		CursorPage: pagination.NewCursorPage(items, res.HasMore, res.NextCursor, res.Total),
		Counts:     participantCountsResponse{Participants: res.Counts.Participants, Applications: res.Counts.Applications, Invitations: res.Counts.Invitations},
	})
}

// approveParticipant godoc
// @Summary  Approve a pending participant
// @Tags     events
// @Produce  json
// @Param    id      path  string  true  "event ID"
// @Param    userID  path  string  true  "participant user ID"
// @Success  200  {object}  response.Response
// @Failure  400  {object}  response.Response
// @Router   /events/{id}/participants/{userID}/approve [post]
func (h *Handler) approveParticipant(ctx *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	userID, ok := parseUserID(ctx)
	if !ok {
		return
	}
	if err := h.useCase.ApproveParticipant(ctx, id, userID, claims.UserID); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithSuccess(ctx)
}

// rejectParticipant godoc
// @Summary  Reject a pending participant
// @Tags     events
// @Produce  json
// @Param    id      path  string  true  "event ID"
// @Param    userID  path  string  true  "participant user ID"
// @Success  200  {object}  response.Response
// @Failure  400  {object}  response.Response
// @Router   /events/{id}/participants/{userID}/reject [post]
func (h *Handler) rejectParticipant(ctx *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	id, ok := parseEventID(ctx)
	if !ok {
		return
	}
	userID, ok := parseUserID(ctx)
	if !ok {
		return
	}
	if err := h.useCase.RejectParticipant(ctx, id, userID, claims.UserID); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithSuccess(ctx)
}

// parseEventID extracts and validates the :id path param.
func parseEventID(ctx *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.FromString(ctx.Param("id"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return uuid.Nil, false
	}
	return id, true
}

// parseUserID extracts and validates the :userID path param.
func parseUserID(ctx *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.FromString(ctx.Param("userID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return uuid.Nil, false
	}
	return id, true
}

// configResponse adds the admin-owned infrastructure flag (stored on the
// event row, never written through the config) to a config response.
func (h *Handler) configResponse(ctx *gin.Context, eventID uuid.UUID, v eventUseCase.EventConfigView) (configResponse, bool) {
	event, err := h.useCase.GetEvent(ctx, eventID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return configResponse{}, false
	}
	out := toConfigResponse(v)
	out.InfrastructureAllowed = event.InfrastructureAllowed
	return out, true
}

func parseEventExerciseParams(ctx *gin.Context) (eventID, exerciseID, userID uuid.UUID, ok bool) {
	claims, found := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !found {
		response.AbortWithUnauthenticated(ctx)
		return uuid.Nil, uuid.Nil, uuid.Nil, false
	}
	if eventID, ok = parseEventID(ctx); !ok {
		return uuid.Nil, uuid.Nil, uuid.Nil, false
	}
	exerciseID, err := uuid.FromString(ctx.Param("exerciseID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return uuid.Nil, uuid.Nil, uuid.Nil, false
	}
	return eventID, exerciseID, claims.UserID, true
}

// updateEventExercise godoc
// @Summary Update: switch the attachment in place to the latest (or given) published version, keeping event overrides
// @Description On a running event whose lab task would ask for more per team (a version with larger devices, an event copy that is larger), the reservation must hold the new size for all teams, else 409 (72508) "Not enough reserved resources, request an extension" and nothing is switched. A change that does not grow the task is not checked.
// @Description Board challenges keep their rows (id, group, order, points, publication, team copies): a task is the same by id or, when a re-import re-issued the ids, by name. Only labs whose content the new version changes are recreated (topology of the team variant, flag links); labs not started yet are re-prepared in place; the rest is kept. Recreating labs that exist needs RecreateStands=true at any time: otherwise nothing is changed and 409 (71813) lists the affected teams (ID, Name) in status.context.teams. Call .../update/preview first for the dry run. A finished event keeps its Labs.
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param exerciseID path string true "event exercise attachment ID"
// @Param body body updateEventExerciseRequest false "target version (default: latest published)"
// @Success 200 {object} response.Response{data=eventExerciseResponse}
// @Router /events/{id}/manage/exercises/{exerciseID}/update [post]
func (h *Handler) updateEventExercise(ctx *gin.Context) {
	eventID, exerciseID, userID, ok := parseEventExerciseParams(ctx)
	if !ok {
		return
	}
	var req updateEventExerciseRequest
	if ctx.Request.ContentLength != 0 {
		if err := ctx.ShouldBindJSON(&req); err != nil {
			response.AbortWithBadRequest(ctx, err)
			return
		}
	}
	value, err := h.useCase.UpdateEventExercise(ctx, eventID, exerciseID, req.ExerciseVersionID, userID, req.RecreateStands)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toEventExerciseResponse(value))
}

// bindRecreateStands reads the optional body of fork and revert.
func bindRecreateStands(ctx *gin.Context) (recreateStandsRequest, bool) {
	var req recreateStandsRequest
	if ctx.Request.ContentLength != 0 {
		if err := ctx.ShouldBindJSON(&req); err != nil {
			response.AbortWithBadRequest(ctx, err)
			return req, false
		}
	}
	return req, true
}

// previewEventExerciseUpdate godoc
// @Summary Dry run of Update to a new version: what the update would do, nothing is changed
// @Description Returns how many stands of how many teams would be recreated (StandsRecreated, TeamsAffected, Teams), how many labs are re-prepared in place because they have not started (StandsReset) or are kept as they are (StandsKept), the tasks added, removed or kept under a new task id, removed tasks with attempts that block the update, and whether the reservation is short. RequiresConfirmation is true when the update recreates running stands: repeat the update with RecreateStands=true only after the organizer confirmed.
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param exerciseID path string true "event exercise attachment ID"
// @Param body body updateEventExerciseRequest false "target version (default: latest published)"
// @Success 200 {object} response.Response{data=eventExerciseUpdatePreviewResponse}
// @Router /events/{id}/manage/exercises/{exerciseID}/update/preview [post]
func (h *Handler) previewEventExerciseUpdate(ctx *gin.Context) {
	eventID, exerciseID, _, ok := parseEventExerciseParams(ctx)
	if !ok {
		return
	}
	var req updateEventExerciseRequest
	if ctx.Request.ContentLength != 0 {
		if err := ctx.ShouldBindJSON(&req); err != nil {
			response.AbortWithBadRequest(ctx, err)
			return
		}
	}
	value, err := h.useCase.PreviewEventExerciseUpdate(ctx, eventID, exerciseID, req.ExerciseVersionID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toEventExerciseUpdatePreviewResponse(value))
}

// forkEventExercise godoc
// @Summary Customize for the event: switch to the event's own copy of the catalog exercise
// @Description On a running event whose lab task would ask for more per team (a version with larger devices, an event copy that is larger), the reservation must hold the new size for all teams, else 409 (72508) "Not enough reserved resources, request an extension" and nothing is switched. A change that does not grow the task is not checked.
// @Description If the version changes what prepared teams run, their stand Labs are recreated; while the set's stage is running this needs RecreateStands=true, else 409 (71813) lists the affected teams in status.context.teams (same as update).
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param exerciseID path string true "event exercise attachment ID"
// @Param body body recreateStandsRequest false "confirmation to recreate running stands"
// @Success 200 {object} response.Response{data=eventExerciseResponse}
// @Router /events/{id}/manage/exercises/{exerciseID}/fork [post]
func (h *Handler) forkEventExercise(ctx *gin.Context) {
	eventID, exerciseID, userID, ok := parseEventExerciseParams(ctx)
	if !ok {
		return
	}
	req, ok := bindRecreateStands(ctx)
	if !ok {
		return
	}
	value, err := h.useCase.ForkEventExercise(ctx, eventID, exerciseID, userID, req.RecreateStands)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toEventExerciseResponse(value))
}

// revertEventExercise godoc
// @Summary Restore the original: switch a fork attachment back to its catalog source
// @Description On a running event whose lab task would ask for more per team (a version with larger devices, an event copy that is larger), the reservation must hold the new size for all teams, else 409 (72508) "Not enough reserved resources, request an extension" and nothing is switched. A change that does not grow the task is not checked.
// @Description If the version changes what prepared teams run, their stand Labs are recreated; while the set's stage is running this needs RecreateStands=true, else 409 (71813) lists the affected teams in status.context.teams (same as update).
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param exerciseID path string true "event exercise attachment ID"
// @Param body body recreateStandsRequest false "confirmation to recreate running stands"
// @Success 200 {object} response.Response{data=eventExerciseResponse}
// @Router /events/{id}/manage/exercises/{exerciseID}/revert [post]
func (h *Handler) revertEventExercise(ctx *gin.Context) {
	eventID, exerciseID, userID, ok := parseEventExerciseParams(ctx)
	if !ok {
		return
	}
	req, ok := bindRecreateStands(ctx)
	if !ok {
		return
	}
	value, err := h.useCase.RevertEventExercise(ctx, eventID, exerciseID, userID, req.RecreateStands)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toEventExerciseResponse(value))
}

// detachEventExercise godoc
// @Summary Detach an exercise from the event (confirm=true when teams already attempted it)
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Param exerciseID path string true "event exercise attachment ID"
// @Param confirm query bool false "confirm detaching an attempted exercise"
// @Success 200 {object} response.Response
// @Router /events/{id}/manage/exercises/{exerciseID} [delete]
func (h *Handler) detachEventExercise(ctx *gin.Context) {
	eventID, exerciseID, userID, ok := parseEventExerciseParams(ctx)
	if !ok {
		return
	}
	if err := h.useCase.DetachEventExercise(ctx, eventID, exerciseID, ctx.Query("confirm") == "true", userID); err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithSuccess(ctx)
}

// updateChallengeHintCosts godoc
// @Summary Override (or reset with null) hint costs of one board challenge
// @Tags events
// @Accept json
// @Produce json
// @Param id path string true "event ID"
// @Param exerciseID path string true "event exercise attachment ID"
// @Param challengeID path string true "event challenge ID"
// @Param body body updateHintCostsRequest true "costs"
// @Success 200 {object} response.Response{data=eventChallengeResponse}
// @Router /events/{id}/manage/exercises/{exerciseID}/challenges/{challengeID}/hints [put]
func (h *Handler) updateChallengeHintCosts(ctx *gin.Context) {
	eventID, exerciseID, _, ok := parseEventExerciseParams(ctx)
	if !ok {
		return
	}
	challengeID, err := uuid.FromString(ctx.Param("challengeID"))
	if err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	var req updateHintCostsRequest
	if err = ctx.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(ctx, err)
		return
	}
	costs := make([]eventUseCase.HintCostInput, 0, len(req.Costs))
	for _, item := range req.Costs {
		costs = append(costs, eventUseCase.HintCostInput{HintID: item.HintID, Cost: item.Cost})
	}
	value, err := h.useCase.UpdateChallengeHintCosts(ctx, eventID, exerciseID, challengeID, costs)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	response.AbortWithData(ctx, toEventChallengeResponse(value))
}

// listHintUnlocks godoc
// @Summary Who unlocked which hint, when and for how much
// @Tags events
// @Produce json
// @Param id path string true "event ID"
// @Success 200 {object} response.Response{data=[]hintUnlockResponse}
// @Router /events/{id}/manage/hint-unlocks [get]
func (h *Handler) listHintUnlocks(ctx *gin.Context) {
	eventID, ok := parseEventID(ctx)
	if !ok {
		return
	}
	items, err := h.useCase.ListHintUnlocks(ctx, eventID)
	if err != nil {
		response.AbortWithError(ctx, err)
		return
	}
	out := make([]hintUnlockResponse, 0, len(items))
	for _, item := range items {
		out = append(out, hintUnlockResponse(item))
	}
	response.AbortWithData(ctx, out)
}

// nonNilStrings keeps a JSON array an array: nil becomes [].
func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// eventEditableFields are the fields the event update changes, for the audit "before and after".
func eventEditableFields(v eventUseCase.EventView) map[string]any {
	if v.ID == uuid.Nil {
		return nil
	}
	return map[string]any{
		"Tag":           v.Tag,
		"Name":          v.Name,
		"AvailableFrom": v.AvailableFrom,
		"ArchiveAt":     v.ArchiveAt,
	}
}
