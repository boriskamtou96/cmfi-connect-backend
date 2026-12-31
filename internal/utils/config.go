package utils

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/boriskamtou96/cmfi-connect-backend/internal/media"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/money"
	"github.com/joho/godotenv"
)

type Config struct {
	DB     DBConfig
	Server ServerConfig
	Token  TokenConfig
	Media  MediaConfig
	Push   PushConfig
	Pay    PaymentsConfig
	// the Premium bought in the App Store and Google Play
	RevenueCat RevenueCatConfig
	Sync       SyncConfig
	Books      BooksConfig
	Email      EmailConfig
}

// EmailConfig: the emails, sent through Brevo (app.brevo.com). Without
// BREVO_API_KEY none is queued nor sent, and the campaigns are closed.
type EmailConfig struct {
	APIKey string
	// Brevo's when empty (a server of its own in tests)
	URL string
	// WebhookToken (BREVO_WEBHOOK_TOKEN, `openssl rand -hex 32`): what Brevo
	// must say to be believed on /v1/webhooks/brevo
	WebhookToken string
	// an address of a domain authenticated in Brevo
	Sender, SenderName string
	// OnlyTo (EMAIL_ONLY_TO, comma-separated): when set, no other address
	// receives an email. For the staging, whose members are real people.
	OnlyTo []string
	// the emails of 24 hours, all together (300 in the free plan), and the
	// part of them a campaign may take
	DailyLimit, CampaignDaily int
	// the public site: its pages and the pictures of the emails
	SiteURL string
}

// BooksConfig: the key of the ZTF Books Partner API (ZTF_BOOKS_API_KEY,
// ztf_test_… or ztf_live_…). Without it, /v1/books answers 503.
type BooksConfig struct {
	APIKey string
	// theirs when empty (a server of its own in tests)
	URL string
}

// SyncConfig: [EncryptionKey] (SYNC_ENCRYPTION_KEY, 32 bytes in base64:
// `openssl rand -base64 32`) encrypts the data the apps synchronise on the
// member's account (Bible, meditations, hymns, fasts…). Kept only in the
// server's configuration, never in the database: save it apart, losing it
// loses those data. Without it, /v1/sync answers 503 and the apps keep their
// data on the phone.
//
// [PreviousKeys] (SYNC_PREVIOUS_ENCRYPTION_KEYS, comma-separated, same form)
// still open what was sealed before a change of key; what is written again
// is sealed with [EncryptionKey]. Keep an old key there until every member
// has synchronised again.
type SyncConfig struct {
	EncryptionKey string
	PreviousKeys  []string
}

type DBConfig struct {
	Driver   string
	Host     string
	Port     string
	Name     string
	Username string
	Password string
	User     string
	SSLMode  string
	Dsn      string
	// the pool of connections (DB_MAX_OPEN_CONNS, DB_MAX_IDLE_CONNS,
	// DB_CONN_MAX_LIFETIME, DB_CONN_MAX_IDLE_TIME): Postgres takes 100 on
	// the VPS, shared with the staging and the backups
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

// ServerConfig: [CORSOrigins] (CORS_ORIGINS, comma-separated:
// "https://admin.cmfi-connect.com,https://cmfi-connect.com") are the sites
// whose browsers may call the API, the web back office on its own domain.
// Without them, outside release mode, http://localhost and http://127.0.0.1
// on any port; in release, none (the apps don't need it).
// [LogLevel] (LOG_LEVEL): debug, info (by default), warn or error.
// [TrustedProxies] (TRUSTED_PROXIES, comma-separated addresses or CIDR) are
// the proxies whose X-Forwarded-For is believed: by default loopback and the
// private networks, where Caddy reaches the API on the VPS. "none" believes
// no header (the API faces the Internet directly).
// [RateLimit] (RATE_LIMIT=off to stop it) slows down the routes without an
// account (sign-in, sign-up, forgotten password) per address and per number.
type ServerConfig struct {
	Port           string
	GinMode        string
	CORSOrigins    []string
	LogLevel       string
	TrustedProxies []string
	RateLimit      bool
}

type TokenConfig struct {
	SecretKey string
	Duration  string
}

// MediaConfig: where the images (posters, photos, profile photos) are kept.
// With [S3Bucket] they go to a bucket (Cloudflare R2 in production), else to
// the folder [Dir]. [PublicURL] ("https://media.cmfi-connect.com", the CDN in
// front of the bucket) makes their links; without it the API serves them at
// /v1/media/<key>.
type MediaConfig struct {
	Dir       string
	PublicURL string

	S3Endpoint        string
	S3Bucket          string
	S3AccessKeyID     string
	S3SecretAccessKey string
	S3Region          string
	// ffmpeg, to compress the sounds of the teachings (FFMPEG_PATH; empty:
	// the one of the PATH, if any)
	FFmpegPath string
}

// PushConfig: the notifications sent to the phones. Without
// [CredentialsFile] (the key of a Firebase service account, kept out of git)
// no push leaves; [PublicURL] ("https://api.cmfi-connect.com") makes the links
// of the images the phones fetch.
type PushConfig struct {
	CredentialsFile string
	PublicURL       string
}

// PaymentsConfig: the payments by mobile money (Wajub). Without
// [WajubSecretKey] (WAJUB_SECRET_KEY, sk_test.… in the sandbox, sk.… in
// production) nobody can pay. Its webhooks are believed only when signed with
// [WajubWebhookSecret] (WAJUB_WEBHOOK_SECRET, the endpoint's secret).
// [WajubProviders] (WAJUB_PROVIDERS) are the operators offered, all of them
// when empty. [WajubFees] (WAJUB_PAYMENT_FEE_RATE, WAJUB_PAYOUT_FEE_RATE,
// 0.05 for 5 %) are the shares Wajub keeps, which its API doesn't tell.
// [PremiumPrices] (PREMIUM_PRICES, "monthly:1500,yearly:12000",
// in [PremiumCurrency]) are the Premium plans sold on the website; the
// Premium they give is kept here, and the apps read it.
//
// The provider is chosen by [Provider] (PAYMENT_PROVIDER: "wajub", the
// default, or "kpay"), without a new version: KPAY-NOW (16/11/2026) needs
// [KPayAPIKey] and [KPaySecretKey] (KPAY_API_KEY, KPAY_SECRET_KEY:
// kpay_test_… in the sandbox, kpay_live_… in production), believes its
// webhooks when signed with [KPayWebhookSecret] (KPAY_WEBHOOK_SECRET),
// offers [KPayProviders] (KPAY_PROVIDERS, all of them when empty) and cards
// with KPAY_CARDS=on.
type PaymentsConfig struct {
	Provider string

	KPayURL           string
	KPayAPIKey        string
	KPaySecretKey     string
	KPayWebhookSecret string
	KPayProviders     []string
	KPayCards         bool

	WajubURL           string
	WajubSecretKey     string
	WajubWebhookSecret string
	WajubProviders     []string
	WajubFees          money.Fees
	// cards (Visa, Mastercard) on Wajub's hosted page: WAJUB_CARDS=on once
	// the Wajub account takes them
	WajubCards bool
	// where a payer comes back after the card page (PAYMENT_RETURN_URL); a
	// page of the site that says to go back to the app
	ReturnURL       string
	PremiumPrices   map[string]int64
	PremiumCurrency string
	// the prices in the other currencies a member pays in (PREMIUM_PRICES_XOF,
	// PREMIUM_PRICES_USD), chosen by the country of their number
	PremiumPricesXOF map[string]int64
	PremiumPricesUSD map[string]int64
}

// RevenueCatConfig: RevenueCat's webhook tells the server the Premium bought
// in the App Store and Google Play. It is believed only with the
// Authorization header set in RevenueCat ([WebhookAuth],
// REVENUECAT_WEBHOOK_AUTH; without it the webhook is refused). [Environment]
// (REVENUECAT_ENVIRONMENT) is the one whose events count here: PRODUCTION
// (the default, the real purchases) on the production server, SANDBOX on the
// staging (TestFlight, the Test Store of the dev app, whose customers are
// "12-dev-<time>"). The events of the other one are answered and set aside.
type RevenueCatConfig struct {
	WebhookAuth string
	Environment string
}

// The environments of RevenueCat's events.
const (
	RevenueCatProduction = "PRODUCTION"
	RevenueCatSandbox    = "SANDBOX"
)

// The payment providers PAYMENT_PROVIDER names.
const (
	ProviderWajub = "wajub"
	ProviderKPay  = "kpay"
)

// Providers: the operators offered by the provider chosen (all of its
// catalogue when empty).
func (p PaymentsConfig) Providers() []string {
	if p.Provider == ProviderKPay {
		return p.KPayProviders
	}
	return p.WajubProviders
}

// PremiumPricesIn: the Premium prices in [currency]: XAF ([PremiumPrices]),
// XOF (those of XAF without prices of their own: the same value) or USD;
// nil for another currency.
func (p PaymentsConfig) PremiumPricesIn(currency string) map[string]int64 {
	switch currency {
	case "XAF":
		return p.PremiumPrices
	case "XOF":
		if len(p.PremiumPricesXOF) > 0 {
			return p.PremiumPricesXOF
		}
		return p.PremiumPrices
	case "USD":
		return p.PremiumPricesUSD
	}
	return nil
}

// Cards: whether the provider chosen takes cards on its hosted page.
func (p PaymentsConfig) Cards() bool {
	if p.Provider == ProviderKPay {
		return p.KPayCards
	}
	return p.WajubCards
}

// LoadConfig loads the configuration from environment variables and returns a Config struct.
func LoadConfig() (*Config, error) {
	return (&Config{}).loadConfig()
}

func (c *Config) LoadConfig() (*Config, error) {
	return c.loadConfig()
}

func (c *Config) loadConfig() (*Config, error) {
	_ = godotenv.Load()

	config := &Config{
		DB: DBConfig{
			Driver:   getEnv("DB_DRIVER", "postgres"),
			Host:     getEnv("DB_HOST", "localhost"),
			Port:     getEnv("DB_PORT", "5432"),
			Name:     getEnv("DB_NAME", "cmfi_connect"),
			User:     getEnv("DB_USER", "postgres"),
			Password: getEnv("DB_PASSWORD", "postgres"),
			SSLMode:  getEnv("DB_SSLMODE", "disable"),
			Dsn:      getEnv("DB_DSN", "postgresql://postgres:postgres@localhost:5432/cmfi_connect?sslmode=disable"),

			MaxOpenConns:    getEnvInt("DB_MAX_OPEN_CONNS", 25),
			MaxIdleConns:    getEnvInt("DB_MAX_IDLE_CONNS", 10),
			ConnMaxLifetime: getEnvDuration("DB_CONN_MAX_LIFETIME", 30*time.Minute),
			ConnMaxIdleTime: getEnvDuration("DB_CONN_MAX_IDLE_TIME", 5*time.Minute),
		},
		Server: ServerConfig{
			Port:        getEnv("PORT", "8080"),
			GinMode:     getEnv("GIN_MODE", "debug"),
			CORSOrigins: getEnvList("CORS_ORIGINS"),
			LogLevel:    getEnv("LOG_LEVEL", "info"),

			TrustedProxies: trustedProxies(),
			RateLimit:      getEnv("RATE_LIMIT", "on") != "off",
		},
		Token: TokenConfig{
			SecretKey: getEnv("TOKEN_SECRET", ""),
			Duration:  getEnv("TOKEN_DURATION", "168h"),
		},
		Media: MediaConfig{
			Dir:               getEnv("MEDIA_DIR", "data/media"),
			PublicURL:         getEnv("MEDIA_PUBLIC_URL", ""),
			S3Endpoint:        getEnv("S3_ENDPOINT", ""),
			S3Bucket:          getEnv("S3_BUCKET", ""),
			S3AccessKeyID:     getEnv("S3_ACCESS_KEY_ID", ""),
			S3SecretAccessKey: getEnv("S3_SECRET_ACCESS_KEY", ""),
			S3Region:          getEnv("S3_REGION", "auto"),
			FFmpegPath:        getEnv("FFMPEG_PATH", ""),
		},
		Push: PushConfig{
			CredentialsFile: getEnv("FIREBASE_CREDENTIALS_FILE", ""),
			PublicURL:       getEnv("PUBLIC_URL", ""),
		},
		Sync: SyncConfig{
			EncryptionKey: getEnv("SYNC_ENCRYPTION_KEY", ""),
			PreviousKeys:  getEnvList("SYNC_PREVIOUS_ENCRYPTION_KEYS"),
		},
		Books: BooksConfig{
			APIKey: getEnv("ZTF_BOOKS_API_KEY", ""),
		},
		Email: EmailConfig{
			APIKey:        getEnv("BREVO_API_KEY", ""),
			WebhookToken:  getEnv("BREVO_WEBHOOK_TOKEN", ""),
			Sender:        getEnv("EMAIL_SENDER", "contact@cmfi-connect.com"),
			SenderName:    getEnv("EMAIL_SENDER_NAME", "CMFI Connect"),
			OnlyTo:        getEnvList("EMAIL_ONLY_TO"),
			DailyLimit:    getEnvInt("BREVO_DAILY_LIMIT", 300),
			CampaignDaily: getEnvInt("BREVO_CAMPAIGN_DAILY", 200),
			SiteURL:       getEnv("SITE_URL", "https://cmfi-connect.com"),
		},
	}
	prices, err := parsePrices("PREMIUM_PRICES", os.Getenv("PREMIUM_PRICES"))
	if err != nil {
		return nil, err
	}
	pricesXOF, err := parsePrices("PREMIUM_PRICES_XOF", os.Getenv("PREMIUM_PRICES_XOF"))
	if err != nil {
		return nil, err
	}
	pricesUSD, err := parsePrices("PREMIUM_PRICES_USD", getEnv("PREMIUM_PRICES_USD", "monthly:5,six_month:25,yearly:50,lifetime:100"))
	if err != nil {
		return nil, err
	}
	fees := money.Fees{PaymentRate: 0.05, WithdrawalRate: 0.05}
	for key, rate := range map[string]*float64{"WAJUB_PAYMENT_FEE_RATE": &fees.PaymentRate, "WAJUB_PAYOUT_FEE_RATE": &fees.WithdrawalRate} {
		if value := os.Getenv(key); value != "" {
			parsed, err := strconv.ParseFloat(value, 64)
			if err != nil || parsed < 0 || parsed >= 1 {
				return nil, fmt.Errorf("%s: a share between 0 and 1 (0.05 for 5 %%)", key)
			}
			*rate = parsed
		}
	}
	provider := strings.ToLower(strings.TrimSpace(getEnv("PAYMENT_PROVIDER", ProviderWajub)))
	if provider != ProviderWajub && provider != ProviderKPay {
		return nil, fmt.Errorf("PAYMENT_PROVIDER: %q or %q", ProviderWajub, ProviderKPay)
	}
	config.Pay = PaymentsConfig{
		Provider:           provider,
		KPayURL:            getEnv("KPAY_BASE_URL", "https://admin.kpay.site"),
		KPayAPIKey:         getEnv("KPAY_API_KEY", ""),
		KPaySecretKey:      getEnv("KPAY_SECRET_KEY", ""),
		KPayWebhookSecret:  getEnv("KPAY_WEBHOOK_SECRET", ""),
		KPayProviders:      getEnvList("KPAY_PROVIDERS"),
		KPayCards:          getEnv("KPAY_CARDS", "off") == "on",
		WajubURL:           getEnv("WAJUB_BASE_URL", "https://api.wajub.com"),
		WajubSecretKey:     getEnv("WAJUB_SECRET_KEY", ""),
		WajubWebhookSecret: getEnv("WAJUB_WEBHOOK_SECRET", ""),
		WajubProviders:     getEnvList("WAJUB_PROVIDERS"),
		WajubFees:          fees,
		WajubCards:         getEnv("WAJUB_CARDS", "off") == "on",
		ReturnURL:          getEnv("PAYMENT_RETURN_URL", "https://cmfi-connect.com/paiement"),
		PremiumPrices:      prices,
		PremiumCurrency:    getEnv("PREMIUM_CURRENCY", "XAF"),
		PremiumPricesXOF:   pricesXOF,
		PremiumPricesUSD:   pricesUSD,
	}
	environment := strings.ToUpper(strings.TrimSpace(getEnv("REVENUECAT_ENVIRONMENT", RevenueCatProduction)))
	if environment != RevenueCatProduction && environment != RevenueCatSandbox {
		return nil, fmt.Errorf("REVENUECAT_ENVIRONMENT: %q or %q", RevenueCatProduction, RevenueCatSandbox)
	}
	config.RevenueCat = RevenueCatConfig{
		WebhookAuth: getEnv("REVENUECAT_WEBHOOK_AUTH", ""),
		Environment: environment,
	}
	return config, nil
}

// parsePrices reads "monthly:1500,yearly:12000": a plan and its price, in
// whole units of the currency.
func parsePrices(name, value string) (map[string]int64, error) {
	prices := map[string]int64{}
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		plan, amount, ok := strings.Cut(item, ":")
		price, err := strconv.ParseInt(strings.TrimSpace(amount), 10, 64)
		if !ok || err != nil || price <= 0 {
			return nil, fmt.Errorf("%s: %q is not plan:price", name, item)
		}
		prices[strings.TrimSpace(plan)] = price
	}
	return prices, nil
}

func getEnv(key string, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// getEnvInt reads a whole number, [defaultValue] when unset or unreadable.
func getEnvInt(key string, defaultValue int) int {
	value, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key)))
	if err != nil {
		return defaultValue
	}
	return value
}

// getEnvDuration reads a duration ("30m", "1h"), [defaultValue] when unset
// or unreadable.
func getEnvDuration(key string, defaultValue time.Duration) time.Duration {
	value, err := time.ParseDuration(strings.TrimSpace(os.Getenv(key)))
	if err != nil {
		return defaultValue
	}
	return value
}

// trustedProxies: TRUSTED_PROXIES, loopback and the private networks when
// unset, nothing for "none".
func trustedProxies() []string {
	proxies := getEnvList("TRUSTED_PROXIES")
	switch {
	case len(proxies) == 0:
		return []string{"127.0.0.1/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"}
	case len(proxies) == 1 && strings.EqualFold(proxies[0], "none"):
		return nil
	}
	return proxies
}

// getEnvList reads a comma-separated variable, each value trimmed, the empty
// ones left out.
func getEnvList(key string) []string {
	values := []string{}
	for _, value := range strings.Split(os.Getenv(key), ",") {
		if value = strings.TrimSpace(value); value != "" {
			values = append(values, value)
		}
	}
	return values
}

// S3 is the bucket of the images, if one is set.
func (m MediaConfig) S3() media.S3Config {
	return media.S3Config{
		Endpoint:        m.S3Endpoint,
		Bucket:          m.S3Bucket,
		AccessKeyID:     m.S3AccessKeyID,
		SecretAccessKey: m.S3SecretAccessKey,
		Region:          m.S3Region,
	}
}
