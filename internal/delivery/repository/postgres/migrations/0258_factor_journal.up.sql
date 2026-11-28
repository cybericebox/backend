-- The journal of the second-factor events of an account (factor.*): who changed which factor and when. The person is both
-- the actor and the subject. No foreign key: the journal outlives the account row. Written in the transaction of the
-- change where there is one, so a change that cannot be journaled does not happen (the operator break-glass).
CREATE TABLE factor_journal
(
    id      bigserial PRIMARY KEY,
    user_id uuid        NOT NULL,
    action  text        NOT NULL,
    at      timestamptz NOT NULL,
    reason  text        NOT NULL DEFAULT ''
);

CREATE INDEX factor_journal_user_idx ON factor_journal (user_id, at DESC);
