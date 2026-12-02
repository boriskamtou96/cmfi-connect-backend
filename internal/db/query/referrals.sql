-- name: CreateReferral :exec
-- A member invited at sign-up; once only (the first invitation stays).
INSERT INTO referrals (inviter_id, invitee_id, kind)
VALUES ($1, $2, $3)
ON CONFLICT (invitee_id) DO NOTHING;

-- name: GetOpenReferralOfInvitee :one
-- The invitation of [invitee_id] not rewarded yet, made 30 days ago at most.
SELECT * FROM referrals
WHERE invitee_id = $1
  AND rewarded_at IS NULL
  AND created_at >= now() - interval '30 days';

-- name: MarkReferralRewarded :execrows
-- Once: two reports saved at the same time give one reward.
UPDATE referrals SET rewarded_at = now()
WHERE id = $1 AND rewarded_at IS NULL;

-- name: CountReferralsRewardedSince :one
-- The invitations of [inviter_id] rewarded since [since] (the yearly cap).
SELECT count(*)::bigint FROM referrals
WHERE inviter_id = @inviter_id AND rewarded_at >= @since::timestamptz;

-- name: GetReferralStats :one
-- What the inviter sees: the members invited, those who made their week.
SELECT count(*)::bigint AS invited,
       count(rewarded_at)::bigint AS active
FROM referrals
WHERE inviter_id = $1;
