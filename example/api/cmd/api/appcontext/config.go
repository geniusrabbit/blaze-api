// Package appcontext provides config options
package appcontext

/**
 ██████╗ ██████╗ ███╗   ██╗███████╗██╗ ██████╗
██╔════╝██╔═══██╗████╗  ██║██╔════╝██║██╔════╝
██║     ██║   ██║██╔██╗ ██║█████╗  ██║██║  ███╗
██║     ██║   ██║██║╚██╗██║██╔══╝  ██║██║   ██║
╚██████╗╚██████╔╝██║ ╚████║██║     ██║╚██████╔╝
 ╚═════╝ ╚═════╝ ╚═╝  ╚═══╝╚═╝     ╚═╝ ╚═════╝
*/

import (
	"encoding/json"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/facebook"
	"golang.org/x/oauth2/google"
	"golang.org/x/oauth2/linkedin"
)

type serverConfig struct {
	HTTP struct {
		Listen string `default:":8080" field:"listen" json:"listen" yaml:"listen" cli:"http-listen" env:"SERVER_HTTP_LISTEN"`
		// Read/WriteTimeout limit the whole request; 0 keeps them off because
		// they also cut long-lived GraphQL websocket subscriptions.
		ReadTimeout       time.Duration `default:"0s" field:"read_timeout" json:"read_timeout" yaml:"read_timeout" env:"SERVER_HTTP_READ_TIMEOUT"`
		WriteTimeout      time.Duration `default:"0s" field:"write_timeout" json:"write_timeout" yaml:"write_timeout" env:"SERVER_HTTP_WRITE_TIMEOUT"`
		ReadHeaderTimeout time.Duration `default:"10s" field:"read_header_timeout" json:"read_header_timeout" yaml:"read_header_timeout" env:"SERVER_HTTP_READ_HEADER_TIMEOUT"`
		IdleTimeout       time.Duration `default:"120s" field:"idle_timeout" json:"idle_timeout" yaml:"idle_timeout" env:"SERVER_HTTP_IDLE_TIMEOUT"`
		ShutdownTimeout   time.Duration `default:"30s" field:"shutdown_timeout" json:"shutdown_timeout" yaml:"shutdown_timeout" env:"SERVER_HTTP_SHUTDOWN_TIMEOUT"`
		MaxBodySize       int64         `default:"10485760" field:"max_body_size" json:"max_body_size" yaml:"max_body_size" env:"SERVER_HTTP_MAX_BODY_SIZE"`
		// CORSOrigins is a comma-separated list of allowed origins (see middleware.CORSConfig)
		CORSOrigins string `default:"" field:"cors_origins" json:"cors_origins" yaml:"cors_origins" env:"SERVER_HTTP_CORS_ORIGINS"`
	}
	GraphQL struct {
		MaxComplexity int  `default:"1000" json:"max_complexity" yaml:"max_complexity" env:"GRAPHQL_MAX_COMPLEXITY"`
		MaxDepth      int  `default:"12" json:"max_depth" yaml:"max_depth" env:"GRAPHQL_MAX_DEPTH"`
		MaxAliases    int  `default:"30" json:"max_aliases" yaml:"max_aliases" env:"GRAPHQL_MAX_ALIASES"`
		Introspection bool `default:"false" json:"introspection" yaml:"introspection" env:"GRAPHQL_INTROSPECTION"`
	} `json:"graphql" yaml:"graphql"`
	Profile struct {
		Mode   string `json:"mode" yaml:"mode" default:"net" env:"SERVER_PROFILE_MODE"`
		Listen string `json:"listen" yaml:"listen" default:"localhost:6060" env:"SERVER_PROFILE_LISTEN"`
	} `json:"profile" yaml:"profile"`
}

type sessionConfig struct {
	CookieName string        `json:"cookie_name" yaml:"cookie_name" default:"sessid" env:"SESSION_COOKIE_NAME"`
	Lifetime   time.Duration `json:"lifetime" yaml:"lifetime" default:"1h" env:"SESSION_LIFETIME"`
	// DevToken is the permanent token which can be used to API access in develop mode
	DevToken     string `json:"dev_token" yaml:"dev_token" env:"SESSION_DEV_TOKEN"`
	DevUserID    uint64 `json:"dev_user_id" yaml:"dev_user_id" env:"SESSION_DEV_USER_ID"`
	DevAccountID uint64 `json:"dev_account_id" yaml:"dev_account_id" env:"SESSION_DEV_ACCOUNT_ID"`
}

type storageConfig struct {
	MasterConnect string `json:"master_connect" yaml:"master_connect" env:"SYSTEM_STORAGE_DATABASE_MASTER_CONNECT"`
	SlaveConnect  string `json:"slave_connect" yaml:"slave_connect" env:"SYSTEM_STORAGE_DATABASE_SLAVE_CONNECT"`
}

type socialAuthProviderEndpoint struct {
	AuthURL       string `json:"auth_url" yaml:"auth_url" env:"AUTH_URL"`
	DeviceAuthURL string `json:"device_auth_url" yaml:"device_auth_url" env:"DEVICE_AUTH_URL"`
	TokenURL      string `json:"token_url" yaml:"token_url" env:"TOKEN_URL"`

	// AuthStyle optionally specifies how the endpoint wants the
	// client ID & client secret sent. The zero value means to
	// auto-detect.
	AuthStyle oauth2.AuthStyle `json:"auth_style" yaml:"auth_style" env:"AUTH_STYLE"`
}

func (en *socialAuthProviderEndpoint) IsEmpty() bool {
	return en.AuthURL == "" && en.DeviceAuthURL == "" && en.TokenURL == ""
}

func (en *socialAuthProviderEndpoint) OAuth2(provider string) oauth2.Endpoint {
	if en.IsEmpty() {
		switch strings.ToLower(provider) {
		case "google":
			return google.Endpoint
		case "facebook":
			return facebook.Endpoint
		case "linkedin":
			return linkedin.Endpoint
		}
	}
	return oauth2.Endpoint{
		AuthURL:       en.AuthURL,
		DeviceAuthURL: en.DeviceAuthURL,
		TokenURL:      en.TokenURL,
		AuthStyle:     en.AuthStyle,
	}
}

type socialAuthProviderConfig struct {
	// ClientID is the application's ID.
	ClientID string `json:"client_id" yaml:"client_id" env:"CLIENT_ID"`

	// ClientSecret is the application's secret.
	ClientSecret string `json:"client_secret" yaml:"client_secret" env:"CLIENT_SECRET"`

	// Endpoint contains the resource server's token endpoint
	// URLs. These are constants specific to each server and are
	// often available via site-specific packages, such as
	// google.Endpoint or github.Endpoint.
	Endpoint socialAuthProviderEndpoint `json:"endpoint" yaml:"endpoint" envPrefix:"ENDPOINT_"`

	// RedirectURL is the URL to redirect users going through
	// the OAuth flow, after the resource owner's URLs.
	RedirectURL string `json:"redirect_url" yaml:"redirect_url" env:"REDIRECT_URL"`

	// Scope specifies optional requested permissions.
	Scopes []string `json:"scopes" yaml:"scopes" env:"SCOPES"`
}

func (s *socialAuthProviderConfig) OAuth2Config(provider string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     s.ClientID,
		ClientSecret: s.ClientSecret,
		Endpoint:     s.Endpoint.OAuth2(provider),
		RedirectURL:  s.RedirectURL,
		Scopes:       s.Scopes,
	}
}

func (s *socialAuthProviderConfig) IsValid() bool {
	return s != nil && s.ClientID != "" && s.ClientSecret != "" && s.RedirectURL != ""
}

type socialAuthConfig struct {
	Google   socialAuthProviderConfig `json:"google" yaml:"google" envPrefix:"GOOGLE_"`
	Facebook socialAuthProviderConfig `json:"facebook" yaml:"facebook" envPrefix:"FACEBOOK_"`
	XCOM     socialAuthProviderConfig `json:"xcom" yaml:"xcom" envPrefix:"XCOM_"` // Ex Twitter
	LinkedIn socialAuthProviderConfig `json:"linkedin" yaml:"linkedin" envPrefix:"LINKEDIN_"`
}

type oauth2Config struct {
	// Secret used by server to preprocess the secrets. Minimal size is 32 symbols
	Secret string `json:"secret" yaml:"secret" env:"OAUTH2_SECRET"`

	// AccessTokenLifespan sets how long an access token is going to be valid. Defaults to one hour.
	AccessTokenLifespan time.Duration `json:"access_token_lifespan" yaml:"access_token_lifespan" env:"OAUTH2_ACCESS_TOKEN_LIFESPAN" default:"1h"`

	// RefreshTokenLifespan sets how long a refresh token is going to be valid. Defaults to 30 days. Set to -1 for
	// refresh tokens that never expire.
	RefreshTokenLifespan time.Duration `json:"refresh_token_lifespan" yaml:"refresh_token_lifespan" env:"OAUTH2_REFRESH_TOKEN_LIFESPAN" default:"720h"`

	// AuthorizeCodeLifespan sets how long an authorize code is going to be valid. Defaults to fifteen minutes.
	AuthorizeCodeLifespan time.Duration `json:"authorize_code_lifespan" yaml:"authorize_code_lifespan" env:"OAUTH2_AUTHORIZE_CODE_LIFESPAN" default:"15m"`

	// Issuer turns on the OAuth authorization server for MCP clients (Claude,
	// ChatGPT, ...): the public base URL of this API, e.g. https://api.example.com.
	Issuer string `json:"issuer" yaml:"issuer" env:"OAUTH2_ISSUER"`

	// ConsentURL is the front-end page where the signed-in user approves a
	// client, e.g. https://app.example.com/oauth/consent.
	ConsentURL string `json:"consent_url" yaml:"consent_url" env:"OAUTH2_CONSENT_URL"`

	// Resources is a comma-separated list of the MCP server URLs tokens may
	// be issued for, e.g. https://mcp.example.com/mcp.
	Resources string `json:"resources" yaml:"resources" env:"OAUTH2_RESOURCES"`

	// HashCost sets the cost of the password hashing cost. Defaults to 12.
	HashCost int `json:"hash_cost" yaml:"hash_cost" env:"OAUTH2_HASH_COST"`

	// DisableRefreshTokenValidation sets the introspection endpoint to disable refresh token validation.
	DisableRefreshTokenValidation bool `json:"disable_refresh_token_validation" yaml:"disable_refresh_token_validation" env:"OAUTH2_DISABLE_REFRESH_TOKEN_VALIDATION"`

	// SendDebugMessagesToClients if set to true, includes error debug messages in response payloads. Be aware that sensitive
	// data may be exposed, depending on your implementation of Fosite. Such sensitive data might include database error
	// codes or other information. Proceed with caution!
	SendDebugMessagesToClients bool `json:"send_debug_messages_to_clients" yaml:"send_debug_messages_to_clients" env:"OAUTH2_SEND_DEBUG_MESSAGES_TO_CLIENTS"`

	// CacheConnect provides functionality of session cache to reduce amount of requests to the database
	// Supports: redis://host:port/dbNum, :memory:, :dummy:
	CacheConnect string `json:"cache_connect" yaml:"cache_connect" env:"OAUTH2_CACHE_CONNECT"`

	// CacheLifetime define the lifetime of elements in the cache
	CacheLifetime time.Duration `json:"cache_lifetime" yaml:"cache_lifetime" env:"OAUTH2_CACHE_LIFETIME"`
}

type passkeyConfig struct {
	// RPID is the domain passkeys are bound to, e.g. example.com. It turns
	// passkeys on; after a change the registered ones stop working.
	RPID string `json:"rp_id" yaml:"rp_id" env:"PASSKEY_RP_ID"`

	// RPName is the service name shown to the user.
	RPName string `json:"rp_name" yaml:"rp_name" env:"PASSKEY_RP_NAME" default:"Example API"`

	// Origins is a comma-separated list of the front-end origins, e.g. https://app.example.com.
	Origins string `json:"origins" yaml:"origins" env:"PASSKEY_ORIGINS"`
}

type permissionConfig struct {
	RoleCacheLifetime time.Duration `json:"role_cache_lifetime" yaml:"role_cache_lifetime" env:"PERMISSIONS_CACHE_LIFETIME" default:"10s"`
}

type superuserConfig struct {
	Email    string `json:"email" yaml:"email" env:"SUPERUSER_EMAIL" default:"super@project.com"`
	Password string `json:"password" yaml:"password" env:"SUPERUSER_PASSWORD"`
}

type systemConfig struct {
	Storage storageConfig `json:"storage" yaml:"storage"`
}

// ConfigType contains all application options
type ConfigType struct {
	ServiceName    string `json:"service_name" yaml:"service_name" env:"SERVICE_NAME" default:"websource.api"`
	DatacenterName string `json:"datacenter_name" yaml:"datacenter_name" env:"DC_NAME" default:"??"`
	Hostname       string `json:"hostname" yaml:"hostname" env:"HOSTNAME"`
	Hostcode       string `json:"hostcode" yaml:"hostcode" env:"HOSTCODE"`

	LogAddr  string `json:"log_addr" default:"" env:"LOG_ADDR"`
	LogLevel string `json:"log_level" default:"info" env:"LOG_LEVEL"`
	// Debug enables development features (the dev token authorizer, config dump).
	// Never enable it in production.
	Debug      bool   `json:"debug" default:"false" env:"DEBUG"`
	LogEncoder string `json:"log_encoder" env:"LOG_ENCODER"`

	// MigrationsDir holds the initial/, fixtures/ and traits/ SQL migrations
	MigrationsDir string `json:"migrations_dir" yaml:"migrations_dir" env:"MIGRATIONS_DIR" default:"/data/migrations"`
	// MigrateOnStart applies the migrations when the API starts
	MigrateOnStart bool `json:"migrate_on_start" yaml:"migrate_on_start" env:"MIGRATE_ON_START" default:"true"`

	Server      serverConfig     `json:"server" yaml:"server"`
	Session     sessionConfig    `json:"session" yaml:"session"`
	System      systemConfig     `json:"system" yaml:"system"`
	Superuser   superuserConfig  `json:"superuser" yaml:"superuser"`
	SocialAuth  socialAuthConfig `json:"social_auth" yaml:"social_auth"`
	OAuth2      oauth2Config     `json:"oauth2" yaml:"oauth2"`
	Passkey     passkeyConfig    `json:"passkey" yaml:"passkey"`
	Permissions permissionConfig `json:"permissions" yaml:"permissions"`
}

// String implementation of Stringer interface.
// Secrets (passwords, client secrets, tokens, connection strings) are masked.
func (cfg *ConfigType) String() (res string) {
	data, err := json.Marshal(cfg)
	if err != nil {
		return `{"error":"` + err.Error() + `"}`
	}
	var tree any
	if err = json.Unmarshal(data, &tree); err != nil {
		return `{"error":"` + err.Error() + `"}`
	}
	if data, err = json.MarshalIndent(redactSecrets(tree), "", "  "); err != nil {
		return `{"error":"` + err.Error() + `"}`
	}
	return string(data)
}

// secretKeyParts mark config keys whose values must never be printed.
var secretKeyParts = []string{"secret", "password", "token", "connect", "dsn", "key"}

func redactSecrets(v any) any {
	switch val := v.(type) {
	case map[string]any:
		for k, item := range val {
			lk := strings.ToLower(k)
			secret := false
			for _, part := range secretKeyParts {
				secret = secret || strings.Contains(lk, part)
			}
			if s, ok := item.(string); secret && ok {
				if s != "" {
					val[k] = "***"
				}
				continue
			}
			val[k] = redactSecrets(item)
		}
	case []any:
		for i := range val {
			val[i] = redactSecrets(val[i])
		}
	}
	return v
}

// IsDebug mode, enabled explicitly with DEBUG=true
func (cfg *ConfigType) IsDebug() bool {
	return cfg.Debug
}

// CORSOrigins returns the allowed CORS origins.
func (cfg *ConfigType) CORSOrigins() []string {
	var origins []string
	for _, o := range strings.Split(cfg.Server.HTTP.CORSOrigins, ",") {
		if o = strings.TrimSpace(o); o != "" {
			origins = append(origins, o)
		}
	}
	return origins
}

// Config global value
var Config ConfigType

// OAuth2Resources returns the resource indicators of the authorization server.
func (cfg *ConfigType) OAuth2Resources() []string {
	var resources []string
	for _, resource := range strings.Split(cfg.OAuth2.Resources, ",") {
		if resource = strings.TrimSpace(resource); resource != "" {
			resources = append(resources, resource)
		}
	}
	return resources
}
