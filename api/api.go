package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/boriskamtou96/cmfi-connect-backend/internal/brevo"
	db "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/kpay"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/media"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/phoneauth"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/push"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/socialauth"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/token"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/utils"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/vault"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/wajub"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/ztfbooks"
	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

type Server struct {
	store            *db.SQLStore
	config           *utils.Config
	jwtAuthenticator token.JWTAuthenticator
	media            media.Store
	push             push.Sender
	// checks the SMS code of "forgot password" (Firebase Authentication)
	phones phoneauth.Verifier
	// checks who signs in with Google or Apple (Firebase Authentication)
	identities socialauth.Verifier
	// re-encodes the sounds of the teachings smaller (nil without ffmpeg),
	// one at a time; compressing waits for them (tests, shutdown)
	audio        media.AudioCompressor
	compressSlot chan struct{}
	compressing  sync.WaitGroup
	// mobile money (nil without WAJUB_SECRET_KEY)
	money MobileMoney
	fees  feesCache
	// the premium gifts given in the background (waited for by tests)
	gifting sync.WaitGroup
	// the webhooks of Wajub done in the background (waited for by tests)
	hooking sync.WaitGroup
	// encrypts the items the app synchronises (nil without
	// SYNC_ENCRYPTION_KEY: /v1/sync answers 503)
	vault *vault.Vault
	// the routes without an account, slowed down (RATE_LIMIT)
	limits rateLimits
	// the catalogue of ZTF Books (nil without ZTF_BOOKS_API_KEY: /v1/books
	// answers 503)
	books *ztfbooks.Catalogue
	// carries the emails (nil without BREVO_API_KEY: none is queued)
	brevo *brevo.Client
}

func New(store *db.SQLStore, cfg *utils.Config) (*Server, error) {
	jwtAuthenticator, err := token.NewPasetoMaker(cfg.Token.SecretKey)
	if err != nil {
		return nil, fmt.Errorf("token.NewPasetoMaker: %w", err)
	}

	// tests build a config by hand: their images go to a temporary folder
	mediaDir := cfg.Media.Dir
	if mediaDir == "" {
		mediaDir = filepath.Join(os.TempDir(), "cmfi-connect-media")
	}
	mediaStore, err := media.NewStore(mediaDir, cfg.Media.S3())
	if err != nil {
		return nil, err
	}
	mediaPrefix = apiMediaPrefix
	if public := strings.TrimSuffix(cfg.Media.PublicURL, "/"); public != "" {
		mediaPrefix = public + "/"
	}

	var sender push.Sender = push.Disabled{}
	var phones phoneauth.Verifier = phoneauth.Disabled{}
	var identities socialauth.Verifier = socialauth.Disabled{}
	if cfg.Push.CredentialsFile != "" {
		firebaseSender, err := push.NewFirebase(context.Background(), cfg.Push.CredentialsFile)
		if err != nil {
			return nil, err
		}
		sender = firebaseSender
		firebasePhones, err := phoneauth.NewFirebase(context.Background(), cfg.Push.CredentialsFile)
		if err != nil {
			return nil, err
		}
		phones = firebasePhones
		firebaseIdentities, err := socialauth.NewFirebase(context.Background(), cfg.Push.CredentialsFile)
		if err != nil {
			return nil, err
		}
		identities = firebaseIdentities
	} else {
		slog.Warn("FIREBASE_CREDENTIALS_FILE is not set: the notifications reach the apps without push, a forgotten password can't be reset by SMS, and nobody signs in with Google or Apple")
	}

	audio := media.FindFFmpeg(cfg.Media.FFmpegPath)
	if audio == nil {
		slog.Warn("ffmpeg not found (FFMPEG_PATH): the sounds of the teachings stay as sent")
	}
	// the provider of the payments, chosen by PAYMENT_PROVIDER
	var money MobileMoney
	switch cfg.Pay.Provider {
	case utils.ProviderKPay:
		if cfg.Pay.KPayAPIKey != "" && cfg.Pay.KPaySecretKey != "" {
			money = kpay.New(cfg.Pay.KPayURL, cfg.Pay.KPayAPIKey, cfg.Pay.KPaySecretKey)
			slog.Info("payments through KPAY-NOW", "sandbox", strings.HasPrefix(cfg.Pay.KPayAPIKey, "kpay_test_"))
			if cfg.Pay.KPayWebhookSecret == "" {
				slog.Warn("KPAY_WEBHOOK_SECRET is not set: the payments are confirmed only by asking KPAY")
			}
		} else {
			slog.Warn("KPAY_API_KEY or KPAY_SECRET_KEY is not set: nobody can pay by mobile money")
		}
	default:
		if cfg.Pay.WajubSecretKey != "" {
			money = wajub.New(cfg.Pay.WajubURL, cfg.Pay.WajubSecretKey, cfg.Pay.WajubFees)
			if cfg.Pay.WajubWebhookSecret == "" {
				slog.Warn("WAJUB_WEBHOOK_SECRET is not set: the payments are confirmed only by asking Wajub")
			}
		} else {
			slog.Warn("WAJUB_SECRET_KEY is not set: nobody can pay by mobile money")
		}
	}
	logRevenueCatSetup(cfg.RevenueCat)
	// the members' synchronised data, encrypted with a key kept out of the
	// database; a wrong key is a mistake to fix before starting
	var syncVault *vault.Vault
	if cfg.Sync.EncryptionKey != "" {
		if syncVault, err = vault.Parse(cfg.Sync.EncryptionKey); err != nil {
			return nil, fmt.Errorf("SYNC_ENCRYPTION_KEY: %w", err)
		}
		if syncVault, err = syncVault.WithPrevious(cfg.Sync.PreviousKeys...); err != nil {
			return nil, fmt.Errorf("SYNC_PREVIOUS_ENCRYPTION_KEYS: %w", err)
		}
	} else {
		slog.Warn("SYNC_ENCRYPTION_KEY is not set: the apps keep their data on the phone only (/v1/sync answers 503)")
	}
	var books *ztfbooks.Catalogue
	if cfg.Books.APIKey != "" {
		books = ztfbooks.New(cfg.Books.URL, cfg.Books.APIKey)
	} else {
		slog.Warn("ZTF_BOOKS_API_KEY is not set: the apps have no books (/v1/books answers 503)")
	}
	var emails *brevo.Client
	if cfg.Email.APIKey != "" {
		emails = brevo.New(cfg.Email.URL, cfg.Email.APIKey, brevo.Address{Email: cfg.Email.Sender, Name: cfg.Email.SenderName})
		slog.Info("emails through Brevo", "sender", cfg.Email.Sender, "only_to", len(cfg.Email.OnlyTo))
		if cfg.Email.WebhookToken == "" {
			slog.Warn("BREVO_WEBHOOK_TOKEN is not set: the server doesn't know the addresses that refuse an email, nor who unsubscribes")
		}
	} else {
		slog.Warn("BREVO_API_KEY is not set: no email leaves")
	}
	return &Server{
		brevo:            emails,
		books:            books,
		vault:            syncVault,
		money:            money,
		store:            store,
		config:           cfg,
		jwtAuthenticator: jwtAuthenticator,
		media:            mediaStore,
		push:             sender,
		phones:           phones,
		identities:       identities,
		audio:            audio,
		compressSlot:     make(chan struct{}, 1),
		limits:           newRateLimits(cfg.Server.RateLimit),
	}, nil
}

func (s *Server) SetupRouter() *gin.Engine {
	// the request id first: every line of a request carries it
	router := gin.New()
	// c.ClientIP() believes X-Forwarded-For only from these (Caddy); from
	// anyone else it is the address of the connection
	if err := router.SetTrustedProxies(s.config.Server.TrustedProxies); err != nil {
		slog.Error("TRUSTED_PROXIES: no proxy believed", "error", err)
		_ = router.SetTrustedProxies(nil)
	}
	router.Use(requestID(), logRequests(), recoverPanics())
	router.Use(cors.New(corsConfig(s.config.Server)))

	router.NoRoute(func(c *gin.Context) {
		resourceNotFoundError(c, "ROUTE")
	})

	router.NoMethod(func(c *gin.Context) {
		methodNotAllowError(c)
	})

	r := router.Group("v1")
	{
		// Ops
		r.GET("/health", s.health)

		users := r.Group("users", limitByIP(s.limits.auth))
		{
			users.POST("/register", s.registerUser)
			users.POST("/login", s.login)
			// forgot password: proven with an SMS code (Firebase)
			users.POST("/password/reset", s.resetPassword)
			// Google or Apple (Firebase): sign in, complete a new account,
			// or link an account that has a password
			users.POST("/social", s.socialSignIn)
			users.POST("/social/register", s.socialRegister)
			users.POST("/social/link", s.socialLink)
		}
		// every other account route needs to be signed in, and acts on one's
		// own account (admins may read any, superadmins may delete any)
		signedInUsers := r.Group("users", authMiddleware(s.jwtAuthenticator))
		{
			signedInUsers.GET("/me", s.getMe)
			signedInUsers.DELETE("/me", s.deleteMe)
			signedInUsers.PUT("/me/password", s.changeMyPassword)
			signedInUsers.PUT("/me/username", s.updateMyUsername)
			signedInUsers.GET("/me/email-preferences", s.getMyEmailPreferences)
			signedInUsers.PUT("/me/email-preferences", s.updateMyEmailPreferences)
			signedInUsers.PUT("/me/avatar", s.uploadMyAvatar)
			signedInUsers.DELETE("/me/avatar", s.deleteMyAvatar)
			signedInUsers.GET("/by-username/:username", s.getMemberByUsername)
			usersWithID := signedInUsers.Group("/:id")
			{
				usersWithID.GET("/", s.getUser)
				usersWithID.PUT("/", s.updateUser)
				usersWithID.DELETE("/", s.deleteUser)
			}
		}

		// for the sign-up form: no account yet
		r.GET("/usernames/availability", limitByIP(s.limits.lookup), s.usernameAvailability)
		r.GET("/invitations/:username", limitByIP(s.limits.lookup), s.getInvitation)
		r.GET("/referrals/me", authMiddleware(s.jwtAuthenticator), s.getMyReferrals)

		// a member blocks or reports another one (invitations to pray)
		members := r.Group("/members", authMiddleware(s.jwtAuthenticator))
		{
			members.GET("/blocked", s.listBlockedMembers)
			members.POST("/:username/block", s.blockMember)
			members.DELETE("/:username/block", s.unblockMember)
		}
		r.POST("/reports", authMiddleware(s.jwtAuthenticator), s.createReport)

		admin := r.Group("/admin", authMiddleware(s.jwtAuthenticator), requireRole(s.store, roleAdmin, roleSuperadmin))
		{
			admin.GET("/staff", s.listStaff)
			admin.GET("/members", s.listAdminMembers)
			// Mes finances: counts by country, small groups hidden
			admin.GET("/finances/stats", s.adminFinanceStats)
			admin.GET("/reports", s.adminListReports)
			admin.PUT("/reports/:id/resolve", s.resolveReport)
			admin.GET("/members/:id", s.getAdminMember)
			// moderation: a photo that has no place in the community
			admin.DELETE("/members/:id/avatar", s.adminDeleteMemberAvatar)
			// a forgotten password: a temporary one, changed at the next sign-in
			admin.POST("/members/:id/password", s.adminResetPassword)
			admin.PUT("/members/:username/role", requireRole(s.store, roleSuperadmin), s.setMemberRole)

			admin.POST("/media", s.uploadMedia)
			// the games: a course comes in as one file, then the admins write
			// it piece by piece (every write answers with the course or the
			// lesson whole)
			admin.POST("/games/import", s.importGameCourse)
			admin.GET("/games/stats", s.getGameStats)
			admin.GET("/games/courses", s.listAdminGameCourses)
			admin.POST("/games/courses", s.createGameCourse)
			admin.GET("/games/courses/:code", s.getAdminGameCourse)
			admin.PUT("/games/courses/:code", s.updateGameCourse)
			admin.POST("/games/courses/:code/levels", s.createGameLevel)
			admin.PUT("/games/courses/:code/levels/order", s.orderGameLevels)
			admin.PUT("/games/levels/:id", s.updateGameLevel)
			admin.DELETE("/games/levels/:id", s.deleteGameLevel)
			admin.POST("/games/levels/:id/lessons", s.createGameLesson)
			admin.PUT("/games/levels/:id/lessons/order", s.orderGameLessons)
			admin.GET("/games/lessons/:id", s.getAdminGameLesson)
			admin.PUT("/games/lessons/:id", s.updateGameLesson)
			admin.DELETE("/games/lessons/:id", s.deleteGameLesson)
			admin.POST("/games/lessons/:id/questions", s.createGameQuestion)
			admin.PUT("/games/lessons/:id/questions/order", s.orderGameQuestions)
			admin.PUT("/games/questions/:id", s.updateGameQuestion)
			admin.DELETE("/games/questions/:id", s.deleteGameQuestion)
			admin.GET("/events", s.adminListEvents)
			admin.POST("/events", s.createEvent)
			admin.PUT("/events/:id", s.updateEvent)
			admin.DELETE("/events/:id", s.deleteEvent)
			admin.PUT("/events/:id/sessions", s.replaceEventSessions)
			admin.POST("/events/:id/duplicate", s.duplicateEvent)
			admin.GET("/events/:id/registrations", s.listEventRegistrations)
			admin.POST("/events/:id/posts", s.createEventPost)
			admin.DELETE("/events/:id/posts/:child", s.deleteEventPost)
			admin.POST("/events/:id/photos", s.addEventPhotos)
			admin.DELETE("/events/:id/photos/:child", s.deleteEventPhoto)

			admin.GET("/prayer/topics", s.adminListPrayerTopics)
			admin.POST("/prayer/topics", s.createPrayerTopic)
			admin.PUT("/prayer/topics/:id", s.updatePrayerTopic)
			admin.DELETE("/prayer/topics/:id", s.deletePrayerTopic)

			admin.GET("/notifications/audience", s.notificationAudience)
			admin.GET("/notifications", s.adminListNotifications)
			admin.POST("/notifications", s.sendNotification)
			admin.GET("/notifications/:id", s.adminGetNotification)

			admin.GET("/emails/overview", s.emailsOverview)
			admin.GET("/emails/audience", s.emailAudience)
			admin.GET("/emails/preview", s.previewAutomaticEmail)
			admin.POST("/emails/preview", s.previewEmailCampaign)
			admin.GET("/emails/campaigns", s.listEmailCampaigns)
			admin.POST("/emails/campaigns", s.createEmailCampaign)
			admin.GET("/emails/campaigns/:id", s.getEmailCampaign)
			admin.PUT("/emails/campaigns/:id", s.updateEmailCampaign)
			admin.DELETE("/emails/campaigns/:id", s.deleteEmailCampaign)
			admin.POST("/emails/campaigns/:id/test", s.testEmailCampaign)
			admin.POST("/emails/campaigns/:id/send", s.sendEmailCampaign)
			admin.POST("/emails/campaigns/:id/cancel", s.cancelEmailCampaign)

			admin.POST("/ministry/nations", s.createNation)
			admin.PUT("/ministry/nations/:id", s.updateNation)
			admin.DELETE("/ministry/nations/:id", s.deleteNation)

			// our missionaries and our heroes
			admin.GET("/ministry/people", s.adminListMinistryPeople)
			admin.POST("/ministry/people", s.createMinistryPerson)
			admin.PUT("/ministry/people/:id", s.updateMinistryPerson)
			admin.DELETE("/ministry/people/:id", s.deleteMinistryPerson)
			// Nos documents: a PDF or a Word file each
			admin.GET("/documents", s.adminListDocuments)
			admin.POST("/documents/files", s.uploadDocumentFile)
			admin.POST("/documents", s.createDocument)
			admin.PUT("/documents/:id", s.updateDocument)
			admin.DELETE("/documents/:id", s.deleteDocument)
			// the categories of Nos documents
			admin.GET("/document-categories", s.adminListDocumentCategories)
			admin.POST("/document-categories", s.createDocumentCategory)
			admin.PUT("/document-categories/:id", s.updateDocumentCategory)
			admin.PUT("/document-categories/:id/archive", s.archiveDocumentCategory)
			// Enseignements: an MP3 or an M4A each
			admin.GET("/teachings", s.adminListTeachings)
			admin.POST("/teachings/files", s.uploadTeachingAudio)
			admin.POST("/teachings", s.createTeaching)
			admin.PUT("/teachings/:id", s.updateTeaching)
			admin.DELETE("/teachings/:id", s.deleteTeaching)
			// the categories and the annual editions of the teachings
			admin.GET("/teaching-categories", s.adminListTeachingCategories)
			admin.POST("/teaching-categories", s.createTeachingCategory)
			admin.PUT("/teaching-categories/:id", s.updateTeachingCategory)
			admin.PUT("/teaching-categories/:id/archive", s.archiveTeachingCategory)
			admin.GET("/teaching-editions", s.adminListTeachingEditions)
			admin.POST("/teaching-editions", s.createTeachingEdition)
			admin.PUT("/teaching-editions/:id", s.updateTeachingEdition)
			admin.DELETE("/teaching-editions/:id", s.deleteTeachingEdition)
			// the series (« Les rencontres dynamiques… », parts 1 to 10)
			admin.GET("/teaching-series", s.adminListTeachingSeries)
			admin.POST("/teaching-series", s.createTeachingSeries)
			admin.PUT("/teaching-series/:id", s.updateTeachingSeries)
			admin.DELETE("/teaching-series/:id", s.deleteTeachingSeries)
			// the speakers of the teachings
			admin.GET("/speakers", s.adminListTeachingSpeakers)
			admin.POST("/speakers", s.createTeachingSpeaker)
			admin.PUT("/speakers/:id", s.updateTeachingSpeaker)
			admin.PUT("/speakers/:id/archive", s.archiveTeachingSpeaker)
			admin.DELETE("/speakers/:id", s.deleteTeachingSpeaker)
			admin.POST("/speakers/merge", s.mergeTeachingSpeakers)

			// the hymn books: each change gives the book a new version
			admin.GET("/hymns/books", s.adminListHymnBooks)
			admin.POST("/hymns/books", s.createHymnBook)
			admin.PUT("/hymns/books/:code", s.updateHymnBook)
			admin.PUT("/hymns/books/:code/hymns/:number", s.saveHymn)
			admin.DELETE("/hymns/books/:code/hymns/:number", s.deleteHymn)

			// the standard items of the report, the same for every member
			admin.GET("/activity-types", s.adminListActivityTypes)
			admin.POST("/activity-types", s.adminCreateActivityType)
			admin.PUT("/activity-types/:id", s.adminUpdateActivityType)
			admin.PUT("/activity-types/:id/archive", s.adminArchiveActivityType)

			// the dashboard: counts only, never who
			admin.GET("/stats", s.adminStats)

			// mobile money: who paid what, and the refunds
			admin.GET("/payments", s.adminListPayments)
			admin.POST("/payments/:id/refund", s.adminRefundPayment)
			// the money of an event, sent to its own confirmed account
			admin.GET("/events/:id/payouts", s.adminEventPayouts)
			admin.PUT("/events/:id/payout-account", s.setEventPayoutAccount)
			admin.POST("/events/:id/payout-account/test", s.retestEventPayoutAccount)
			admin.POST("/events/:id/payouts", s.forwardEventMoney)

			// Premium offered, 1 to 3 months, to a member or a group
			admin.GET("/premium/offers", s.adminListPremiumOffers)
			admin.POST("/premium/offers", s.offerPremium)
			admin.DELETE("/premium/offers/:id", s.revokePremiumOffer)
			admin.POST("/premium/members/:username/revoke", s.revokeMemberPremium)
		}

		// the images of the events: public links with random names
		r.GET("/media/:key", s.serveMedia)

		events := r.Group("/events", authMiddleware(s.jwtAuthenticator))
		{
			events.GET("/", s.listEvents)
			events.GET("/:id", s.getEvent)
			events.PUT("/:id/registration", s.registerForEvent)
			events.DELETE("/:id/registration", s.unregisterFromEvent)
			// a paid event: the registration is made once the money arrived
			events.POST("/:id/payments", s.payForEvent)
		}

		// mobile money (Wajub): the operators, a payment followed by its
		// member; Wajub's webhooks, believed only when signed
		payments := r.Group("/payments", authMiddleware(s.jwtAuthenticator))
		{
			payments.GET("/providers", s.listPaymentProviders)
			payments.POST("/predict-provider", s.predictPaymentProvider)
			payments.GET("/:id", s.getPayment)
		}
		// « Faire un don »: an amount chosen, paid like the rest
		r.POST("/donations", authMiddleware(s.jwtAuthenticator), s.donate)
		r.POST("/wajub/webhooks", s.wajubWebhook)
		r.POST("/kpay/webhooks", s.kpayWebhook)
		// the Premium bought in the App Store and Google Play, from RevenueCat
		r.POST("/webhooks/revenuecat", s.revenueCatWebhook)
		// what became of the emails, from Brevo
		r.POST("/webhooks/brevo", s.brevoWebhook)
		// the button of an email: yes or no to the news, without an account
		r.GET("/emails/news", limitByIP(s.limits.lookup), s.getNewsOfLink)
		r.POST("/emails/news", limitByIP(s.limits.lookup), s.setNewsOfLink)

		// Premium sold on the website (the stores forbid it in the apps)
		r.GET("/premium/plans", s.listPremiumPlans)
		premium := r.Group("/premium", authMiddleware(s.jwtAuthenticator))
		{
			premium.POST("/payments", s.payForPremium)
			premium.GET("/status", s.getPremiumStatus)
			premium.DELETE("/renewal", s.stopPremiumRenewal)
		}

		profiles := r.Group("/profiles").Use(authMiddleware(s.jwtAuthenticator))
		{
			profiles.POST("/", s.createProfile)
			profiles.GET("/", s.getProfile)
			profiles.PUT("/", s.updateProfile)
		}

		authorities := r.Group("/authorities").Use(authMiddleware(s.jwtAuthenticator))
		{
			authorities.POST("/", s.createAuthority)
			authorities.GET("/", s.listAuthorities)
			authorities.GET("/requests", s.listAuthorityRequests)
			authorities.POST("/requests/:id/accept", s.answerAuthorityRequest(authorityAccepted))
			authorities.POST("/requests/:id/decline", s.answerAuthorityRequest(authorityDeclined))
			authorities.GET("/:id", s.getAuthorityById)
			authorities.DELETE("/:id", s.deleteAuthority)
			authorities.PUT("/:id/sharing", s.setAuthoritySharing)
			authorities.PUT("/:id/finance-sharing", s.setAuthorityFinanceSharing)
			authorities.PUT("/:id/disciple-maker", s.chooseDiscipleMaker)
		}
		// the members who chose the signed-in member as one of their authorities,
		// and the reports they share
		r.GET("/disciples", authMiddleware(s.jwtAuthenticator), s.listDisciples)
		r.GET("/disciples/overdue", authMiddleware(s.jwtAuthenticator), s.listOverdueDisciples)
		r.POST("/disciples/nudge", authMiddleware(s.jwtAuthenticator), s.nudgeDisciples)
		// the signed-in member stops accompanying one of them
		r.DELETE("/disciples/:id", authMiddleware(s.jwtAuthenticator), s.removeDisciple)
		r.GET("/disciples/:id/reports", authMiddleware(s.jwtAuthenticator), s.listDiscipleReports)
		// their month of Mes finances, in percents and yes/no, when they share it
		r.GET("/disciples/:id/finances", authMiddleware(s.jwtAuthenticator), s.getDiscipleFinances)

		// a period of reports sent in the app to the member authorities, and
		// their answers
		sendings := r.Group("/report-sendings", authMiddleware(s.jwtAuthenticator))
		{
			sendings.POST("", s.sendReport)
			sendings.GET("/received", s.listReceivedReports)
			sendings.GET("/sent", s.listSentReports)
			sendings.POST("/:id/read", s.readReportSending)
			sendings.POST("/:id/reply", s.replyReportSending)
		}

		activityTypes := r.Group("/activities").Use(authMiddleware(s.jwtAuthenticator))
		{
			activityTypes.GET("/", s.listActivityTypes)
			activityTypes.POST("/", s.createActivityType)
			activityTypes.PUT("/:id", s.updateActivityType)
			activityTypes.DELETE("/:id", s.archiveActivityType)
			activityTypes.PUT("/:id/goal", s.setActivityGoal)
		}

		reports := r.Group("/reports").Use(authMiddleware(s.jwtAuthenticator))
		{
			reports.GET("/", s.listDailyReports)
			reports.GET("/summary", s.getReportSummary)
			reports.GET("/:date", s.getDailyReport)
			reports.PUT("/:date", s.saveDailyReport)
		}

		// Mes lectures: the books named by the LLC item of the reports
		// the games: the path of a course, a lesson to play
		games := r.Group("/games", authMiddleware(s.jwtAuthenticator))
		{
			games.GET("/path", s.getGamePath)
			games.GET("/lessons/:id", s.getGameLesson)
			games.GET("/courses/:code/download", s.downloadGameCourse)
			games.POST("/lessons/:id/results", s.submitGameLesson)
			games.GET("/leaderboard", s.getGameLeaderboard)
			games.PUT("/me", s.updateGamePlayer)
			games.GET("/daily", s.getGameDaily)
			games.POST("/daily/results", s.submitGameDaily)
		}

		reading := r.Group("/reading").Use(authMiddleware(s.jwtAuthenticator))
		{
			reading.GET("/books", s.listReadingBooks)
			reading.POST("/books", s.createReadingBook)
			reading.PUT("/books/:id", s.updateReadingBook)
			reading.PUT("/books/:id/status", s.setReadingBookStatus)
			reading.DELETE("/books/:id", s.deleteReadingBook)
			reading.GET("/stats", s.getReadingStats)
			reading.GET("/search", s.searchBooks)
		}

		// the catalogue of ZTF Books
		books := r.Group("/books", authMiddleware(s.jwtAuthenticator))
		{
			books.GET("/home", s.getBooksHome)
			books.GET("/series", s.listBookSeries)
			books.GET("/topics", s.listBookTopics)
			books.GET("/authors/:id", s.getBookAuthor)
			books.GET("", s.listBooks)
			books.GET("/:id", s.getBook)
		}

		hymnBooks := r.Group("/hymns").Use(authMiddleware(s.jwtAuthenticator))
		{
			hymnBooks.GET("/books", s.listHymnBooks)
			hymnBooks.GET("/books/:code", s.getHymnBook)
			hymnBooks.GET("/books/:code/:number", s.getHymn)
		}

		// the prayer module: topics of the community, own lists, retreats
		// and importunity topics
		prayer := r.Group("/prayer", authMiddleware(s.jwtAuthenticator))
		{
			prayer.GET("/topics", s.listPrayerTopics)
			prayer.GET("/topics/:id", s.getPrayerTopic)
			prayer.PUT("/topics/:id/prayed", s.setPrayedPoints)

			prayer.GET("/people", s.listPrayerPeople)
			prayer.POST("/people", s.createPrayerPerson)
			prayer.POST("/people/prayed", s.markPrayerPeoplePrayed)
			prayer.PUT("/people/:id", s.updatePrayerPerson)
			prayer.DELETE("/people/:id", s.deletePrayerPerson)

			prayer.GET("/retreats", s.listPrayerRetreats)
			prayer.GET("/retreats/presence", s.prayerRetreatPresence)
			prayer.PUT("/retreats/:day/:moment", s.savePrayerRetreat)
			prayer.DELETE("/retreats/:day/:moment", s.deletePrayerRetreat)

			prayer.GET("/importunities", s.listImportunities)
			prayer.POST("/importunities", s.createImportunity)
			prayer.GET("/importunities/family", s.getFamily)
			prayer.GET("/importunities/link/:code", s.previewImportunityLink)
			prayer.POST("/importunities/link/:code/join", s.joinImportunityLink)
			prayer.GET("/importunities/:id", s.getImportunity)
			prayer.PUT("/importunities/:id", s.updateImportunity)
			prayer.DELETE("/importunities/:id", s.deleteImportunity)
			prayer.POST("/importunities/:id/count", s.countProclamations)
			prayer.POST("/importunities/:id/invitations", s.inviteToImportunity)
			prayer.PUT("/importunities/:id/answer", s.answerImportunity)
			prayer.DELETE("/importunities/:id/membership", s.leaveImportunity)
			prayer.POST("/importunities/:id/link", s.shareImportunity)
			prayer.DELETE("/importunities/:id/link", s.resetImportunityLink)
		}

		// our ministry: the nations where it is present
		ministry := r.Group("/ministry", authMiddleware(s.jwtAuthenticator))
		{
			ministry.GET("/nations", s.listNations)
			ministry.GET("/people", s.listMinistryPeople)
		}

		documents := r.Group("/documents", authMiddleware(s.jwtAuthenticator))
		{
			documents.GET("", s.listDocuments)
			documents.GET("/categories", s.listDocumentCategories)
		}

		teachings := r.Group("/teachings", authMiddleware(s.jwtAuthenticator))
		{
			teachings.GET("", s.listTeachings)
			teachings.GET("/categories", s.listTeachingCategories)
			teachings.GET("/speakers", s.listTeachingSpeakers)
			teachings.GET("/facets", s.listTeachingFacets)
		}

		// the phones that receive push notifications, and the member's
		// notifications (the announcements of the admins)
		devices := r.Group("/devices", authMiddleware(s.jwtAuthenticator))
		{
			devices.PUT("", s.registerDevice)
			devices.DELETE("/:token", s.unregisterDevice)
		}
		// Suivi des âmes, each member's own
		souls := r.Group("/souls", authMiddleware(s.jwtAuthenticator))
		{
			souls.GET("", s.listSouls)
			souls.PUT("/:id", s.saveSoul)
			souls.DELETE("/:id", s.deleteSoul)
		}
		// the member's own data synchronised between their phones
		syncing := r.Group("/sync", authMiddleware(s.jwtAuthenticator))
		{
			syncing.GET("", s.listSync)
			syncing.POST("", s.pushSync)
		}
		// Mes finances, each member's own
		finances := r.Group("/finances", authMiddleware(s.jwtAuthenticator))
		{
			finances.GET("/profile", s.getFinanceProfile)
			finances.PUT("/profile", s.saveFinanceProfile)
			finances.GET("/months/:month", s.getFinanceMonth)
			finances.PUT("/months/:month/envelopes/:id", s.setFinanceBudget)
			finances.POST("/entries", s.createFinanceEntry)
			finances.PUT("/entries/:id", s.updateFinanceEntry)
			finances.DELETE("/entries/:id", s.deleteFinanceEntry)
			finances.GET("/envelopes", s.listFinanceEnvelopes)
			finances.POST("/envelopes", s.createFinanceEnvelope)
			finances.PUT("/envelopes/:id", s.updateFinanceEnvelope)
			finances.DELETE("/envelopes/:id", s.deleteFinanceEnvelope)
			finances.GET("/debts", s.listDebts)
			finances.POST("/debts", s.createDebt)
			finances.PUT("/debts/:id", s.updateDebt)
			finances.DELETE("/debts/:id", s.deleteDebt)
			finances.POST("/debts/:id/payments", s.addDebtPayment)
			finances.DELETE("/debts/:id/payments/:paymentId", s.deleteDebtPayment)
		}
		notifications := r.Group("/notifications", authMiddleware(s.jwtAuthenticator))
		{
			notifications.GET("", s.listMyNotifications)
			notifications.GET("/:id", s.getMyNotification)
			notifications.PUT("/:id/read", s.readNotification)
		}
	}

	return router
}

// corsConfig lets the browsers of the allowed sites call the API (the web back
// office, on its own domain, with a Bearer token and no cookie). A request from
// any other site is refused (403); the apps send no Origin and aren't concerned.
func corsConfig(server utils.ServerConfig) cors.Config {
	allowed := make(map[string]bool, len(server.CORSOrigins))
	for _, origin := range server.CORSOrigins {
		allowed[strings.ToLower(strings.TrimSuffix(origin, "/"))] = true
	}
	// without CORS_ORIGINS: the local sites in development, none in release
	local := len(allowed) == 0 && server.GinMode != gin.ReleaseMode
	if len(allowed) == 0 && !local {
		slog.Warn("CORS_ORIGINS is not set: no browser on another site can call the API")
	}
	return cors.Config{
		AllowOriginFunc: func(origin string) bool {
			return allowed[strings.ToLower(origin)] || (local && isLocalOrigin(origin))
		},
		AllowMethods: []string{http.MethodGet, http.MethodPost, http.MethodPut,
			http.MethodPatch, http.MethodDelete, http.MethodOptions},
		AllowHeaders:     []string{"Origin", "Content-Type", "Accept", "Authorization", "Accept-Language"},
		ExposeHeaders:    []string{"Content-Length", "Content-Disposition", requestIDHeader},
		AllowCredentials: false,
		MaxAge:           12 * time.Hour,
	}
}

// isLocalOrigin tells whether a site runs on this machine:
// http://localhost or http://127.0.0.1, on any port.
func isLocalOrigin(origin string) bool {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "http" || "http://"+parsed.Host != origin {
		return false
	}
	host := parsed.Hostname()
	return host == "localhost" || host == "127.0.0.1"
}
