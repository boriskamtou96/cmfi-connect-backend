package api

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/token"
	"github.com/gin-gonic/gin"
)

// The link of an importunity topic: a participant shares it, whoever opens it
// joins the topic, without an invitation. The code in it is a secret (topics
// have numbers that follow each other); the author resets it to stop it.

type importunityLinkResponse struct {
	Code string `json:"code"`
}

// newShareCode: 16 characters (a-z, 2-7), 80 random bits.
func newShareCode() string {
	return strings.ToLower(rand.Text()[:16])
}

// POST /v1/prayer/importunities/:id/link: the code of the link, made the
// first time.
func (s *Server) shareImportunity(c *gin.Context) {
	importunity, member, ok := s.loadImportunity(c)
	if !ok {
		return
	}
	if member.Status != "joined" {
		c.JSON(http.StatusForbidden, NewErrorResponse(http.StatusForbidden, "NOT_PARTICIPANT", db.ErrNotParticipant))
		return
	}
	if importunity.Status != "open" {
		c.JSON(http.StatusConflict, NewErrorResponse(http.StatusConflict, "IMPORTUNITY_CLOSED", db.ErrImportunityClosed))
		return
	}
	code, err := s.store.ShareImportunity(c, db.ShareImportunityParams{ID: importunity.ID, Code: newShareCode()})
	if err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, importunityLinkResponse{Code: code})
}

// DELETE /v1/prayer/importunities/:id/link: the author stops the link already
// shared; the next sharing makes another one.
func (s *Server) resetImportunityLink(c *gin.Context) {
	importunity, _, ok := s.loadImportunity(c)
	if !ok {
		return
	}
	authUser := c.MustGet(authorizationPayloadKey).(*token.Payload)
	if importunity.OwnerID != authUser.ID {
		forbiddenError(c)
		return
	}
	if err := s.store.ResetImportunityLink(c, importunity.ID); err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusNoContent, nil)
}

// loadImportunityLink finds the topic of the link of the URL, and the place of
// the signed-in member in it ("invited" for one who is not in it yet). A block
// between the member and the author, either way, hides the topic; a closed one
// takes nobody new.
func (s *Server) loadImportunityLink(c *gin.Context) (db.Importunity, db.ImportunityMember, bool) {
	none := func() (db.Importunity, db.ImportunityMember, bool) {
		return db.Importunity{}, db.ImportunityMember{}, false
	}
	authUser := c.MustGet(authorizationPayloadKey).(*token.Payload)
	importunity, err := s.store.GetImportunityByShareCode(c, c.Param("code"))
	if errors.Is(err, sql.ErrNoRows) {
		resourceNotFoundError(c, "Importunity")
		return none()
	}
	if err != nil {
		internalServerError(c, err)
		return none()
	}
	member, err := s.store.GetImportunityMember(c, db.GetImportunityMemberParams{ImportunityID: importunity.ID, UserID: authUser.ID})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		internalServerError(c, err)
		return none()
	}
	if member.Status == "joined" {
		return importunity, member, true
	}
	for _, pair := range [][2]int64{{authUser.ID, importunity.OwnerID}, {importunity.OwnerID, authUser.ID}} {
		kept, err := s.withoutBlockers(c, pair[0], []int64{pair[1]})
		if err != nil {
			internalServerError(c, err)
			return none()
		}
		if len(kept) == 0 {
			resourceNotFoundError(c, "Importunity")
			return none()
		}
	}
	if importunity.Status != "open" {
		c.JSON(http.StatusConflict, NewErrorResponse(http.StatusConflict, "IMPORTUNITY_CLOSED", db.ErrImportunityClosed))
		return none()
	}
	return importunity, db.ImportunityMember{ImportunityID: importunity.ID, UserID: authUser.ID, Status: "invited"}, true
}

// GET /v1/prayer/importunities/link/:code: the topic before joining it, without
// the names of who prays.
func (s *Server) previewImportunityLink(c *gin.Context) {
	importunity, member, ok := s.loadImportunityLink(c)
	if !ok {
		return
	}
	authUser := c.MustGet(authorizationPayloadKey).(*token.Payload)
	responses, err := s.importunityResponses(c, []myImportunity{{importunity, member}}, authUser.ID)
	if err != nil {
		internalServerError(c, err)
		return
	}
	apiResponse(c, http.StatusOK, responses[0])
}

// POST /v1/prayer/importunities/link/:code/join: the member prays for it.
func (s *Server) joinImportunityLink(c *gin.Context) {
	importunity, member, ok := s.loadImportunityLink(c)
	if !ok {
		return
	}
	if member.Status != "joined" {
		var err error
		member, err = s.store.JoinImportunity(c, db.JoinImportunityParams{ImportunityID: importunity.ID, UserID: member.UserID})
		if err != nil {
			internalServerError(c, err)
			return
		}
	}
	s.sendImportunity(c, http.StatusOK, importunity, member)
}
