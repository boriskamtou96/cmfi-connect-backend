package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/token"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/usernames"
	"github.com/gin-gonic/gin"
)

// Invitations (« Inviter des amis »): a member signs up with the pseudo of the
// one who invited them. When the invitee has filled 7 reports in their first
// 30 days, both are offered a month of Premium; the inviter 12 at most a year.

const (
	referralFriend   = "friend"
	referralDisciple = "disciple"
	// the reports that make a first week, counted from the day of the sign-up
	referralReportDays = 7
	// how long the invitee has for them
	referralWindow = 30 * 24 * time.Hour
	// the months a member can receive for inviting, over 365 days
	referralMaxMonths = 12
)

var referralInviteeTitles = map[string]string{
	"fr": "Ta première semaine avec Dieu",
	"en": "Your first week with God",
	"de": "Deine erste Woche mit Gott",
	"es": "Tu primera semana con Dios",
	"ar": "أسبوعك الأول مع الله",
	"zh": "你与神同行的第一周",
	"hi": "परमेश्वर के साथ तुम्हारा पहला हफ़्ता",
}

var referralInviteeBodies = map[string]string{
	"fr": "Un mois de Premium t'est offert. Merci d'avoir tenu ta semaine !",
	"en": "A month of Premium is offered to you. Thank you for keeping your week!",
	"de": "Ein Monat Premium ist dir geschenkt. Danke, dass du deine Woche durchgehalten hast!",
	"es": "Te regalamos un mes de Premium. ¡Gracias por cumplir tu semana!",
	"ar": "شهر من Premium هدية لك. شكرًا لأنك أتممت أسبوعك!",
	"zh": "送你一个月的 Premium。谢谢你坚持完这一周！",
	"hi": "तुम्हें एक महीने का Premium उपहार में मिला है। अपना हफ़्ता पूरा करने के लिए धन्यवाद!",
}

var referralInviterTitles = map[string]string{
	"fr": "Merci d'avoir invité %s",
	"en": "Thank you for inviting %s",
	"de": "Danke, dass du %s eingeladen hast",
	"es": "Gracias por invitar a %s",
	"ar": "شكرًا لأنك دعوت %s",
	"zh": "谢谢你邀请了 %s",
	"hi": "%s को आमंत्रित करने के लिए धन्यवाद",
}

var referralInviterBodies = map[string]string{
	"fr": "%s a tenu sa première semaine : un mois de Premium t'est offert.",
	"en": "%s kept their first week: a month of Premium is offered to you.",
	"de": "%s hat die erste Woche durchgehalten: Ein Monat Premium ist dir geschenkt.",
	"es": "%s cumplió su primera semana: te regalamos un mes de Premium.",
	"ar": "أتمّ %s أسبوعه الأول: شهر من Premium هدية لك.",
	"zh": "%s 坚持完了第一周：送你一个月的 Premium。",
	"hi": "%s ने अपना पहला हफ़्ता पूरा किया: तुम्हें एक महीने का Premium उपहार में मिला है।",
}

// GET /v1/invitations/:username (no account): the first name of the member
// who invites, for « Invité par Paul » at sign-up. Nothing else.
func (s *Server) getInvitation(c *gin.Context) {
	card, err := s.memberCardByUsername(c, usernames.Normalize(c.Param("username")))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			resourceNotFoundError(c, "member")
			return
		}
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, gin.H{"first_name": card.FirstName})
}

type referralsResponse struct {
	// the members who signed up with the member's pseudo
	Invited int `json:"invited"`
	// those who made their first week
	Active int `json:"active"`
	// the months received for inviting over 365 days, and the most
	MonthsThisYear int `json:"months_this_year"`
	MaxMonths      int `json:"max_months"`
}

// GET /v1/referrals/me: what the member's invitations gave.
func (s *Server) getMyReferrals(c *gin.Context) {
	authUser := c.MustGet(authorizationPayloadKey).(*token.Payload)
	stats, err := s.store.GetReferralStats(c, authUser.ID)
	if err != nil {
		internalServerError(c, err)
		return
	}
	months, err := s.store.CountReferralsRewardedSince(c, db.CountReferralsRewardedSinceParams{
		InviterID: authUser.ID,
		Since:     time.Now().AddDate(-1, 0, 0),
	})
	if err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, referralsResponse{
		Invited:        int(stats.Invited),
		Active:         int(stats.Active),
		MonthsThisYear: int(min(months, referralMaxMonths)),
		MaxMonths:      referralMaxMonths,
	})
}

// recordInvitation: [userID] signed up invited by [invitedBy] (a pseudo, « @ »
// and case allowed); [asDisciple]: they asked the inviter to be their disciple
// maker, a request the inviter accepts. An unknown pseudo, or one's own, is
// ignored: the account is made all the same.
func (s *Server) recordInvitation(c *gin.Context, userID int64, invitedBy string, asDisciple bool) {
	username := usernames.Normalize(invitedBy)
	if username == "" {
		return
	}
	inviter, err := s.memberCardByUsername(c, username)
	if err != nil || inviter.ID == userID {
		return
	}
	kind := referralFriend
	if asDisciple {
		kind = referralDisciple
	}
	if err := s.store.CreateReferral(c, db.CreateReferralParams{
		InviterID: inviter.ID, InviteeID: userID, Kind: kind,
	}); err != nil {
		slog.Error("cannot record an invitation", "user", userID, "error", err)
		return
	}
	if asDisciple {
		if _, err := s.askLinkedAuthority(c, userID, inviter, true); err != nil {
			slog.Error("cannot ask the disciple maker of an invitation", "user", userID, "error", err)
		}
	}
}

// giveReferralGifts: called after each report of [inviteeID]. The first
// week made (7 report days since the sign-up, in 30 days): a month of
// Premium to the invitee and to the inviter, once.
func (s *Server) giveReferralGifts(ctx context.Context, inviteeID int64) {
	referral, err := s.store.GetOpenReferralOfInvitee(ctx, inviteeID)
	if err != nil {
		return
	}
	year, month, day := referral.CreatedAt.In(time.Local).Date()
	signedUp := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	rows, err := s.store.ListReportDays(ctx, db.ListReportDaysParams{
		UserIds:  []int64{inviteeID},
		FromDate: signedUp,
		ToDate:   today(),
	})
	if err != nil || len(rows) < referralReportDays {
		return
	}
	if time.Since(referral.CreatedAt) > referralWindow {
		return
	}
	if marked, err := s.store.MarkReferralRewarded(ctx, referral.ID); err != nil || marked == 0 {
		return
	}

	invitee, err := s.store.ListMemberCards(ctx, []int64{inviteeID, referral.InviterID})
	if err != nil {
		slog.Error("cannot read the members of an invitation", "referral", referral.ID, "error", err)
		return
	}
	cards := map[int64]db.ListMemberCardsRow{}
	for _, card := range invitee {
		cards[card.ID] = card
	}
	if offer := s.giveReferralMonth(ctx, cards[inviteeID], "invitee"); offer != 0 {
		s.pushToMember(inviteeID, referralInviteeTitles, referralInviteeBodies, "", "premium_gift", offer)
	}
	rewarded, err := s.store.CountReferralsRewardedSince(ctx, db.CountReferralsRewardedSinceParams{
		InviterID: referral.InviterID,
		Since:     time.Now().AddDate(-1, 0, 0),
	})
	if err != nil || rewarded > referralMaxMonths {
		return
	}
	if offer := s.giveReferralMonth(ctx, cards[referral.InviterID], "inviter"); offer != 0 {
		s.pushToMember(referral.InviterID, referralInviterTitles, referralInviterBodies,
			cards[inviteeID].FirstName, "premium_gift", offer)
	}
}

// giveReferralMonth offers a month of Premium to [member] for an invitation
// ([role]: invitee or inviter), without the push of the gift (the invitation
// says its own words). Not to the team (Premium offered already) nor to a
// Premium for life. The offer, or 0 when none was given.
func (s *Server) giveReferralMonth(ctx context.Context, member db.ListMemberCardsRow, role string) int64 {
	if member.ID == 0 {
		return 0
	}
	if r, err := s.store.GetUserRole(ctx, member.ID); err != nil || r == roleAdmin || r == roleSuperadmin {
		return 0
	}
	if lifetime, _, err := s.premiumBought(ctx, member.ID); err != nil || lifetime {
		return 0
	}
	audience, _ := json.Marshal(map[string]any{"username": member.Username, "referral": role})
	offer, err := s.store.CreatePremiumOffer(ctx, db.CreatePremiumOfferParams{
		Months:       1,
		Audience:     audience,
		Note:         "Parrainage",
		Notify:       false,
		MembersCount: 1,
	})
	if err != nil {
		slog.Error("cannot create a referral gift", "user", member.ID, "error", err)
		return 0
	}
	if err := s.store.CreatePremiumGifts(ctx, db.CreatePremiumGiftsParams{
		OfferID: offer.ID, UserIds: []int64{member.ID}, Months: 1,
	}); err != nil {
		slog.Error("cannot create a referral gift", "user", member.ID, "error", err)
		return 0
	}
	s.giveGifts(ctx, sql.NullInt64{Int64: offer.ID, Valid: true}, 1)
	slog.Info("premium offered for an invitation", "user", member.ID, "role", role, "offer", offer.ID)
	return offer.ID
}
