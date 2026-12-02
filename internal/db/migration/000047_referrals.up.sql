-- Who invited whom (« Inviter des amis »): a member is invited once, by the
-- pseudo of the one who invites. When the invitee has filled 7 reports in
-- their first 30 days, both are offered a month of Premium (rewarded_at).
CREATE TABLE referrals (
    id BIGSERIAL PRIMARY KEY,
    inviter_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    invitee_id BIGINT NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
    -- friend: the personal link; disciple: the link of a disciple maker
    kind TEXT NOT NULL DEFAULT 'friend' CHECK (kind IN ('friend', 'disciple')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    rewarded_at TIMESTAMPTZ,
    CHECK (inviter_id <> invitee_id)
);

CREATE INDEX referrals_inviter_idx ON referrals (inviter_id, rewarded_at);
