package assistant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/gofrs/uuid"
	"github.com/rs/zerolog/log"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/model"
	assistantModel "github.com/cybericebox/backend/internal/model/assistant"
	exerciseModel "github.com/cybericebox/backend/internal/model/exercise"
	mediaModel "github.com/cybericebox/backend/internal/model/media"
	"github.com/cybericebox/backend/internal/model/rbac"
	adminAuditUseCase "github.com/cybericebox/backend/internal/useCase/adminAudit"
	exerciseUseCase "github.com/cybericebox/backend/internal/useCase/exercise"
	appErr "github.com/cybericebox/backend/pkg/err"
)

type (
	// Importer is the authorized import path of the exercise use case.
	Importer interface {
		AuthorizeImport(ctx context.Context, actor exerciseUseCase.Actor, ownerEventID *uuid.UUID) error
		ArchiveLimits(ctx context.Context) exerciseModel.ArchiveLimits
		ImportRawArchive(ctx context.Context, actor exerciseUseCase.Actor, in exerciseUseCase.ImportExerciseInput) (exerciseUseCase.ArchiveImportStart, error)
		QueueArchiveImport(ctx context.Context, in exerciseUseCase.QueueImportInput) (uuid.UUID, error)
		ArchiveImportJob(ctx context.Context, id, user uuid.UUID) (exerciseUseCase.ImportJobView, error)
		// EditedArchiveTarget is the task an archive is the edited version of (ExerciseID uuid.Nil: a new task) and what the
		// edit started from.
		EditedArchiveTarget(ctx context.Context, actor exerciseUseCase.Actor, archive []byte, lim exerciseModel.ArchiveLimits) (exerciseUseCase.EditTarget, error)
		// StaleDraftError is the 409 of an edit whose working copy has moved on (the current revision and who saved it).
		StaleDraftError(ctx context.Context, exerciseID uuid.UUID) error
		// ArchiveCarriesSecretValue: the archive holds the value of a secret variable (the brain never sets one).
		ArchiveCarriesSecretValue(archive []byte, lim exerciseModel.ArchiveLimits) (bool, error)
		PreviewArchiveImport(ctx context.Context, actor exerciseUseCase.Actor, in exerciseUseCase.PreviewArchiveInput) (exerciseUseCase.ArchiveImportPreview, error)
		CommitArchiveImport(ctx context.Context, actor exerciseUseCase.Actor, in exerciseUseCase.CommitArchiveInput) (exerciseUseCase.ArchiveImportStart, error)
	}
	// SaveStore remembers how a session was saved. A save is claimed first (pending), then done with the task or failed;
	// the claim is atomic, so one request owns it.
	SaveStore interface {
		Get(ctx context.Context, session string, author uuid.UUID) (assistantModel.Save, bool, error)
		Claim(ctx context.Context, session string, author uuid.UUID, archiveHash string, now, staleBefore time.Time) (bool, error)
		SetJob(ctx context.Context, session string, author, job uuid.UUID) error
		Complete(ctx context.Context, session string, author, exercise uuid.UUID) (bool, error)
		Fail(ctx context.Context, session string, author uuid.UUID, code int) error
		SetNotified(ctx context.Context, session string, author uuid.UUID) error
		Unsettled(ctx context.Context, since time.Time, limit int) ([]assistantModel.Save, error)
	}
	// FileStore stores the archive for a background import (the media use case).
	FileStore interface {
		UploadFile(ctx context.Context, name, contentType string, r io.Reader, createdBy uuid.UUID) (mediaModel.File, error)
		// DiscardFile removes a stored file of its owner that nothing came to use.
		DiscardFile(ctx context.Context, id, owner uuid.UUID) error
	}
)

// SaveSession saves the finished task of a session into the platform catalog as the caller and tells the brain the
// task's id so it can end the session with `saved`:
//
//  1. fetch the archive from the brain,
//  2. claim the save (a row per session and author: pending, with the archive's hash),
//  3. import it through the authorized import path (catalog target, the caller is the author) and complete the row,
//  4. POST {"exercise_id"} to the brain.
//
// An import that fails is the platform's own error, the row is marked failed (the next save claims it again) and the
// brain is not told. An archive that names device image files imports in the background: the call returns done=false
// once the job is queued and recorded, and the leader loop (SettleSaves) completes the row and tells the brain when the
// job is done, which is the page's `saved` event.
//
// A repeated save never imports again: of a done save it tells the brain the stored task, of a pending one it follows
// the job or, for an import still running inside another request, answers done=false. Two saves at once: one claims,
// the other answers done=false. No lock is held while the import runs. done=true: the brain was told.
func (u *UseCase) SaveSession(ctx context.Context, actor exerciseUseCase.Actor, sessionID string) (done bool, err error) {
	if u.importer == nil || u.saves == nil {
		return false, assistantModel.ErrAssistantUnavailable.Err()
	}
	rec, found, err := u.saves.Get(ctx, sessionID, actor.UserID)
	if err != nil {
		return false, model.ErrPlatform.WithError(err).WithMessage("Failed to read the assistant save").Err()
	}
	if found {
		done, claimable, advanceErr := u.advance(ctx, rec)
		if advanceErr != nil || !claimable {
			return done, advanceErr
		}
	}
	return u.start(ctx, actor, sessionID)
}

const (
	// claimLease is how long a claim without an import job is trusted: an import made inside a request is done within it,
	// and a claim older than it belongs to a request that died.
	claimLease = 5 * time.Minute
	// recordAttempts is how often the result of an import is written before giving up.
	recordAttempts = 3
	recordPause    = 50 * time.Millisecond
)

// start fetches the archive, claims the save and imports: at once, or as a queued background job.
func (u *UseCase) start(ctx context.Context, actor exerciseUseCase.Actor, sessionID string) (bool, error) {
	archive, err := u.fetchArchive(ctx, actor.UserID, sessionID)
	if err != nil {
		return false, err
	}
	lim := u.importer.ArchiveLimits(ctx)
	images := u.namesImages(archive, lim)
	// The brain never sets a secret value: they are entered in the catalog. An archive that carries one is refused, whether it is a
	// new task or the edit of one.
	if carries, carryErr := u.importer.ArchiveCarriesSecretValue(archive, lim); carryErr != nil {
		return false, importError(carryErr)
	} else if carries {
		return false, assistantModel.ErrAssistantSecretValue.Err()
	}
	// The edit of a task that came from the platform (a provide_task) goes back into that task as its new working version.
	target, err := u.importer.EditedArchiveTarget(ctx, actor, archive, lim)
	if err != nil {
		return false, editTargetError(err)
	}
	edited := target.ExerciseID
	// Data keys that gate (A.3 #89): under AUTHZ_MODE keys a new task needs the authoring key of its target before
	// anything is claimed (a refusal leaves no claim behind); an edit is checked by the write access to the task.
	if edited == uuid.Nil && (images || authz.ModeOf(ctx) == authz.ModeKeys) {
		// Checked before the claim: a refusal must not leave a claim behind.
		if err = u.importer.AuthorizeImport(ctx, actor, nil); err != nil {
			return false, err
		}
	}
	// An edit of a task of the platform is previewed before anything is claimed: it may ask the author to confirm.
	var plan *editPlan
	if edited != uuid.Nil {
		if plan, err = u.prepareEdit(ctx, actor, archive, target); err != nil {
			return false, err
		}
	}
	sum := sha256.Sum256(archive)
	now := u.now().UTC()
	claimed, err := u.saves.Claim(ctx, sessionID, actor.UserID, hex.EncodeToString(sum[:]), now, now.Add(-claimLease))
	if err != nil {
		u.discardSource(ctx, actor, plan)
		return false, model.ErrPlatform.WithError(err).WithMessage("Failed to claim the assistant save").Err()
	}
	if !claimed {
		// Another request owns it and will tell the brain; the archive this one stored is not used.
		u.discardSource(ctx, actor, plan)
		return false, nil
	}
	rec := assistantModel.Save{Session: sessionID, Author: actor.UserID}
	if plan != nil {
		return u.commitEdit(ctx, rec, actor, plan)
	}
	if images {
		return false, u.queue(ctx, rec, actor, archive)
	}
	start, importErr := u.importer.ImportRawArchive(ctx, actor, exerciseUseCase.ImportExerciseInput{Archive: archive, CreatedBy: actor.UserID, Limits: lim})
	if importErr != nil {
		return false, u.failed(ctx, rec, importError(importErr))
	}
	if start.JobID != uuid.Nil {
		return false, u.recordJob(ctx, rec, start.JobID)
	}
	rec.ExerciseID, err = onlyExercise(start)
	if err != nil {
		return false, u.failed(ctx, rec, err)
	}
	if err = u.complete(ctx, rec); err != nil {
		return false, err
	}
	return true, u.notify(ctx, rec)
}

// editPlan is an edit that is ready to be committed: the stored archive, and the preview item whose revision the commit confirms.
type editPlan struct {
	source exerciseUseCase.PreviewArchiveInput
	item   exerciseUseCase.ArchiveImportPreviewItem
}

// prepareEdit stores the archive of an edit and previews the update of the task it came from (nothing is claimed or written yet).
// An edit is applied only on top of the working copy it started from: the document says which revision of the working copy it
// was given (none, or the draft at that revision; an export of a task with a working copy is always of the working copy), and
// a working copy that has changed since, appeared or gone is the concurrent-edit 409 (ErrDraftModified, with the current
// revision and who saved it). The commit then confirms the preview's revision, which binds the task's state as the preview saw it.
func (u *UseCase) prepareEdit(ctx context.Context, actor exerciseUseCase.Actor, archive []byte, edit exerciseUseCase.EditTarget) (*editPlan, error) {
	target := edit.ExerciseID
	if u.files == nil {
		return nil, assistantModel.ErrAssistantUnavailable.Err()
	}
	stored, err := u.files.UploadFile(ctx, "assistant-task.cybericebox.zip", "application/zip", bytes.NewReader(archive), actor.UserID)
	if err != nil {
		return nil, err
	}
	plan := &editPlan{source: exerciseUseCase.PreviewArchiveInput{FileID: stored.ID, FixedExerciseID: target}}
	// The stored archive serves only this edit: whatever refuses it removes the file again.
	refuse := func(cause error) (*editPlan, error) {
		u.discardSource(ctx, actor, plan)
		return nil, cause
	}
	preview, err := u.importer.PreviewArchiveImport(ctx, actor, plan.source)
	if err != nil {
		return refuse(importError(err))
	}
	if len(preview.Items) != 1 {
		return refuse(assistantModel.ErrAssistantImportFailed.WithPublicContext("tasks", len(preview.Items)).Err())
	}
	plan.item = preview.Items[0]
	if plan.item.DraftRevision != edit.Base.DraftRevision || (edit.Base.DraftRevision == "" && !samePublished(plan.item.PublishedVersionID, edit.Base.PublishedVersionID)) {
		// The working copy moved on, appeared or went; or, for an edit with no working copy, another version was published (or
		// the published one withdrawn) since the export.
		return refuse(u.importer.StaleDraftError(ctx, target))
	}
	return plan, nil
}

// samePublished says whether the task's published version now is the one an edit was exported at (uuid.Nil: none).
func samePublished(now *uuid.UUID, then uuid.UUID) bool {
	if now == nil {
		return then == uuid.Nil
	}
	return *now == then
}

// discardSource removes the archive an edit stored for its preview when nothing will import it. Best effort: the media collector
// removes what is left after its grace.
func (u *UseCase) discardSource(ctx context.Context, actor exerciseUseCase.Actor, plan *editPlan) {
	if plan == nil || u.files == nil {
		return
	}
	if err := u.files.DiscardFile(context.WithoutCancel(ctx), plan.source.FileID, actor.UserID); err != nil {
		log.Warn().Err(err).Str("file", plan.source.FileID.String()).Msg("The stored archive of an assistant edit was not removed; the media cleanup removes it")
	}
}

// editTargetError is the refusal of an edit whose task the user may no longer edit, that is gone or archived, in the assistant's
// own codes (the page shows them); other errors are those of the import.
func editTargetError(err error) error {
	switch {
	case errors.Is(err, exerciseModel.ErrExerciseForbidden.Err()):
		return assistantModel.ErrAssistantEditForbidden.WithError(err).Err()
	case errors.Is(err, exerciseModel.ErrExerciseNotFound.Err()):
		return assistantModel.ErrAssistantEditGone.WithError(err).Err()
	case errors.Is(err, exerciseModel.ErrExerciseArchived.Err()):
		return assistantModel.ErrAssistantEditArchived.WithError(err).Err()
	}
	return importError(err)
}

// commitEdit brings the edited task back into the task it came from, as its new working version: committed with the
// confirmation of the preview and with the kept secrets put back. The outcome is recorded as for a new task: done at once, or a
// queued job.
func (u *UseCase) commitEdit(ctx context.Context, rec assistantModel.Save, actor exerciseUseCase.Actor, plan *editPlan) (bool, error) {
	start, err := u.importer.CommitArchiveImport(ctx, actor, exerciseUseCase.CommitArchiveInput{
		PreviewArchiveInput: plan.source,
		ConfirmedUpdates:    []exerciseUseCase.ConfirmedImportUpdate{{ItemKey: plan.item.ItemKey, Revision: plan.item.ConfirmationRevision, ReplaceDraft: plan.item.ReplacesDraft}},
		RestoreKeptSecrets:  true,
	})
	if start.JobID != uuid.Nil && err == nil {
		// The queued job reads the stored archive.
		return false, u.recordJob(ctx, rec, start.JobID)
	}
	// Imported at once or refused: the stored archive is not needed any more.
	u.discardSource(ctx, actor, plan)
	if err != nil {
		return false, u.failed(ctx, rec, importError(err))
	}
	if rec.ExerciseID, err = onlyExercise(start); err != nil {
		return false, u.failed(ctx, rec, err)
	}
	if err = u.complete(ctx, rec); err != nil {
		return false, err
	}
	return true, u.notify(ctx, rec)
}

// queue stores the archive as a file and queues the background import of the claimed save.
func (u *UseCase) queue(ctx context.Context, rec assistantModel.Save, actor exerciseUseCase.Actor, archive []byte) error {
	job, err := u.queueWithImages(ctx, actor, archive)
	if err != nil {
		return u.failed(ctx, rec, err)
	}
	return u.recordJob(ctx, rec, job)
}

// recordJob writes the queued job to the claim. The job runs on its own: if this write fails the claim stays pending
// without a job and, after the lease, the save starts again.
func (u *UseCase) recordJob(ctx context.Context, rec assistantModel.Save, job uuid.UUID) error {
	err := u.retry(ctx, func(ctx context.Context) error { return u.saves.SetJob(ctx, rec.Session, rec.Author, job) })
	if err != nil {
		log.Error().Err(err).Str("job", job.String()).Msg("The queued assistant import is not recorded")
		return model.ErrPlatform.WithError(err).WithMessage("Failed to record the queued assistant import").Err()
	}
	return nil
}

// complete writes the imported task to the claim. The import has no idempotency key of its own (a raw import creates a
// new task each time), so a failed write is retried before it is given up.
func (u *UseCase) complete(ctx context.Context, rec assistantModel.Save) error {
	var changed bool
	err := u.retry(ctx, func(ctx context.Context) (err error) {
		changed, err = u.saves.Complete(ctx, rec.Session, rec.Author, rec.ExerciseID)
		return err
	})
	if err != nil {
		log.Error().Err(err).Str("exercise", rec.ExerciseID.String()).Msg("The imported assistant task is not recorded")
		return model.ErrPlatform.WithError(err).WithMessage("Failed to record the imported assistant task").Err()
	}
	if changed {
		u.recordAudit(ctx, rec)
	}
	return nil
}

// recordAudit writes the admin audit entry of a task the assistant saved, once (when the claim becomes done), whichever
// request or the leader finished it: the same entry shape the middleware writes for a normal import (actor, the task as
// the target), with the source named. The task exists: a failed write is only logged.
func (u *UseCase) recordAudit(ctx context.Context, rec assistantModel.Save) {
	if u.audit == nil {
		return
	}
	err := u.audit(context.WithoutCancel(ctx), adminAuditUseCase.Entry{
		ActorID: rec.Author, Permission: string(rbac.PermSelf), Method: http.MethodPost,
		Route: "/api/assistant/sessions/:id/save", ResponseStatus: http.StatusOK,
		Target: "exercise:" + rec.ExerciseID.String() + " source:assistant",
	})
	if err != nil {
		log.Warn().Err(err).Msg("Failed to record the audit entry of an assistant save")
	}
}

// retry runs the write a few times, detached from a client that left, so an import that happened is recorded.
func (u *UseCase) retry(ctx context.Context, write func(context.Context) error) (err error) {
	detached := context.WithoutCancel(ctx)
	for attempt := range recordAttempts {
		if err = write(detached); err == nil {
			return nil
		}
		if attempt < recordAttempts-1 {
			time.Sleep(recordPause)
		}
	}
	return err
}

// failed marks the claim failed with the error's stable code (so the next save claims it again), tells the brain
// best-effort (so a second open tab sees it; the leader retries if this does not get through) and returns the error that
// ended it.
func (u *UseCase) failed(ctx context.Context, rec assistantModel.Save, cause error) error {
	rec.FailureCode = failureCode(cause)
	detached := context.WithoutCancel(ctx)
	if err := u.saves.Fail(detached, rec.Session, rec.Author, rec.FailureCode); err != nil {
		log.Error().Err(err).Msg("Failed to mark the assistant save as failed")
		return cause
	}
	u.tellFailure(detached, rec)
	return cause
}

// failureCode is the stable code of an error (our catalog's FullCode); a failure without one is a failed import.
func failureCode(err error) int {
	var typed appErr.Error
	if errors.As(err, &typed) {
		if code := typed.StatusCode().FullCode(); code != 0 {
			return code
		}
	}
	return importFailedCode()
}

func importFailedCode() int {
	return assistantModel.ErrAssistantImportFailed.Err().StatusCode().FullCode()
}

// tellFailure is notifyFailed for a request that already has its answer: a failure to tell is only logged, the row stays
// failed and unnotified for the leader.
func (u *UseCase) tellFailure(ctx context.Context, rec assistantModel.Save) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := u.notifyFailed(ctx, rec); err != nil {
		log.Warn().Err(err).Msg("The brain was not told that the assistant save failed; it is retried")
	}
}

// notifyFailed tells the brain the save failed with its code (save_failed, idempotent, retried like save until it gets
// through) and records that it did. The brain answering that the session has no archive, no longer exists, or does not
// take the call is final: there is nothing more to tell it.
func (u *UseCase) notifyFailed(ctx context.Context, rec assistantModel.Save) error {
	code := rec.FailureCode
	if code == 0 {
		code = importFailedCode()
	}
	body, err := json.Marshal(map[string]int{"code": code})
	if err != nil {
		return err
	}
	resp, err := u.Proxy(ctx, rec.Author, Call{
		Method: http.MethodPost, Path: "/v1/assistant/sessions/" + rec.Session + "/save_failed",
		Header: http.Header{"Content-Type": {"application/json"}}, Body: bytes.NewReader(body), ContentLength: int64(len(body)),
	})
	if err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
	} else if !finalForBrain(err) {
		return err
	}
	if err = u.saves.SetNotified(ctx, rec.Session, rec.Author); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to record that the brain was told").Err()
	}
	return nil
}

// finalForBrain says the brain's refusal will not change by asking again.
func finalForBrain(err error) bool {
	for _, final := range []appErr.ErrorCreator{
		assistantModel.ErrAssistantRejected, assistantModel.ErrAssistantNotFound, assistantModel.ErrAssistantNotReady,
		assistantModel.ErrAssistantGone, assistantModel.ErrAssistantForbidden,
	} {
		if errors.Is(err, final.Err()) {
			return true
		}
	}
	return false
}

// advance moves a stored save forward. A done save is announced to the brain (again when it was announced before: the
// brain's save is idempotent and the page may have missed `saved`). A pending save with a job follows the job (done:
// complete and announce; failed: mark failed). A pending save without a job is an import running in another request,
// until its lease ends. claimable says a new request may claim the row (failed, or a claim whose request died).
func (u *UseCase) advance(ctx context.Context, rec assistantModel.Save) (done, claimable bool, err error) {
	switch rec.State {
	case assistantModel.SaveDone:
		return true, false, u.notify(ctx, rec)
	case assistantModel.SaveFailed:
		return false, true, nil
	}
	if rec.JobID == uuid.Nil {
		return false, !u.now().Before(rec.ClaimedAt.Add(claimLease)), nil
	}
	state, ids, failure, err := u.jobOutcome(ctx, rec)
	if err != nil {
		return false, false, err
	}
	switch state {
	case exerciseModel.ImportJobDone:
		if len(ids) != 1 {
			return false, true, u.failJob(ctx, rec, importFailedCode())
		}
		rec.ExerciseID = ids[0]
		if err = u.complete(ctx, rec); err != nil {
			return false, false, err
		}
		return true, false, u.notify(ctx, rec)
	case exerciseModel.ImportJobFailed:
		return false, true, u.failJob(ctx, rec, failure)
	}
	return false, false, nil
}

// failJob marks a save whose background import failed (or vanished) as failed with its code and tells the brain; if that
// does not get through the leader retries it.
func (u *UseCase) failJob(ctx context.Context, rec assistantModel.Save, code int) error {
	if code == 0 {
		code = importFailedCode()
	}
	rec.FailureCode = code
	if err := u.saves.Fail(ctx, rec.Session, rec.Author, code); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to mark the assistant save as failed").Err()
	}
	u.tellFailure(ctx, rec)
	return nil
}

// jobOutcome reads the state of the background import of a save as its author. A job that is gone counts as failed.
// A failed job brings its own error code.
func (u *UseCase) jobOutcome(ctx context.Context, rec assistantModel.Save) (state exerciseModel.ImportJobState, ids []uuid.UUID, failure int, err error) {
	job, err := u.importer.ArchiveImportJob(ctx, rec.JobID, rec.Author)
	if err != nil {
		if errors.Is(err, exerciseModel.ErrImportJobNotFound.Err()) {
			return exerciseModel.ImportJobFailed, nil, importFailedCode(), nil
		}
		return "", nil, 0, err
	}
	if job.Error != nil {
		failure = job.Error.Code
	}
	return job.State, job.ExerciseIDs, failure, nil
}

// notify tells the brain the task of the save and records that it did.
func (u *UseCase) notify(ctx context.Context, rec assistantModel.Save) error {
	body, err := json.Marshal(map[string]string{"exercise_id": rec.ExerciseID.String()})
	if err != nil {
		return err
	}
	resp, err := u.Proxy(ctx, rec.Author, Call{
		Method: http.MethodPost, Path: "/v1/assistant/sessions/" + rec.Session + "/save",
		Header: http.Header{"Content-Type": {"application/json"}}, Body: bytes.NewReader(body), ContentLength: int64(len(body)),
	})
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if err = u.saves.SetNotified(ctx, rec.Session, rec.Author); err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to record that the brain was told").Err()
	}
	return nil
}

const (
	// SettleInterval is how often the leader follows the background imports of saves and retries announcements.
	SettleInterval = 10 * time.Second
	// settleWindow: a save older than this is left alone.
	settleWindow = 7 * 24 * time.Hour
	settleBatch  = 50
)

// SettleSaves finishes the saves that wait for the leader: it follows queued imports (a done job completes the save and
// tells the brain, a failed one marks it failed with its code and tells the brain, so the page can save again) and
// announces outcomes (tasks and failures) the brain was not told yet. Every step is a compare-and-set on the save, so two replicas settling the same one do no harm. A failure of one
// save does not stop the others. Only the leader replica runs it.
func (u *UseCase) SettleSaves(ctx context.Context) error {
	if u.saves == nil || u.importer == nil || !u.Enabled() {
		return nil
	}
	list, err := u.saves.Unsettled(ctx, u.now().Add(-settleWindow), settleBatch)
	if err != nil {
		return model.ErrPlatform.WithError(err).WithMessage("Failed to list the assistant saves").Err()
	}
	var errs []error
	for _, item := range list {
		if item.State == assistantModel.SaveFailed {
			// A failure the brain was not told yet.
			err = u.notifyFailed(ctx, item)
		} else {
			_, _, err = u.advance(ctx, item)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// queueWithImages (after AuthorizeImport) stores the archive as a file of the caller and queues the background import that pushes the images.
func (u *UseCase) queueWithImages(ctx context.Context, actor exerciseUseCase.Actor, archive []byte) (uuid.UUID, error) {
	if u.files == nil {
		return uuid.Nil, model.ErrPlatform.WithMessage("Image import is not wired").Err()
	}
	stored, err := u.files.UploadFile(ctx, "assistant-task.cybericebox.zip", "application/zip", bytes.NewReader(archive), actor.UserID)
	if err != nil {
		return uuid.Nil, err
	}
	return u.importer.QueueArchiveImport(ctx, exerciseUseCase.QueueImportInput{Source: exerciseModel.ImportSourceFile, SourceID: stored.ID, CreatedBy: actor.UserID})
}

func (u *UseCase) fetchArchive(ctx context.Context, user uuid.UUID, sessionID string) ([]byte, error) {
	resp, err := u.Proxy(ctx, user, Call{Method: http.MethodGet, Path: "/v1/assistant/sessions/" + sessionID + "/archive"})
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := exerciseUseCase.ReadArchiveBytes(resp.Body, u.importer.ArchiveLimits(ctx).ArchiveBytes)
	if err != nil {
		return nil, importError(err)
	}
	return data, nil
}

// importError keeps a typed error of the import (its code and public context reach the page); an untyped failure of the
// archive itself (a broken zip) is a failed import, the rest of the untyped ones stay internal.
func importError(failure error) error {
	failure = exerciseUseCase.ArchivePasswordError(failure)
	var typed appErr.Error
	switch {
	case errors.As(failure, &typed):
		return failure
	case exerciseUseCase.IsArchiveFormatError(failure):
		return assistantModel.ErrAssistantImportFailed.WithError(failure).Err()
	default:
		return model.ErrPlatform.WithError(failure).WithMessage("Failed to import the finished task").Err()
	}
}

func onlyExercise(start exerciseUseCase.ArchiveImportStart) (uuid.UUID, error) {
	if len(start.Exercises) != 1 {
		return uuid.Nil, assistantModel.ErrAssistantImportFailed.WithPublicContext("tasks", len(start.Exercises)).Err()
	}
	return start.Exercises[0].ID, nil
}
