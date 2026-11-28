-- How often a person started the enrolment of a first second factor (each start mails a confirmation link), per hour.
-- It outlives second_factor_pending (which is deleted on confirmation and replaced on a restart), so a thief of the
-- password cannot spam the owner's mailbox by starting the enrolment again and again. window_start opens the hour that
-- starts counts; rows of an ended window are purged by the retention job.
CREATE TABLE second_factor_starts
(
    user_id      uuid PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    window_start timestamptz NOT NULL,
    starts       integer     NOT NULL
);
