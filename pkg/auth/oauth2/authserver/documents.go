package authserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ory/fosite"
)

// MetadataDocumentOptions configure client ids that are URLs of a client
// metadata document (OAuth Client ID Metadata Documents), as Claude,
// ChatGPT and VS Code use them.
type MetadataDocumentOptions struct {
	// HTTPClient fetches the documents. The default refuses private,
	// loopback and link-local addresses, redirects and proxies; replace it
	// only with a client that keeps such protection.
	HTTPClient *http.Client
	// AllowedHosts, if set, limits document hosts (e.g. "claude.ai",
	// "chatgpt.com"). Empty allows any public host.
	AllowedHosts []string
	// CacheLifetime of a fetched document when the answer sets no max-age.
	// Default one hour; max-age is honoured between a minute and a day.
	CacheLifetime time.Duration
	// MaxEntries cached. Default 1000.
	MaxEntries int
}

const (
	maxDocumentBytes      = 64 << 10
	documentFetchTimeout  = 5 * time.Second
	documentFailureLife   = time.Minute
	minDocumentCacheLife  = time.Minute
	maxDocumentCacheLife  = 24 * time.Hour
	defaultDocumentsCache = 1000
)

var errDocument = fosite.ErrInvalidClient.WithHint("The client metadata document could not be used.")

// documentClient is a client described by a metadata document.
type documentClient struct {
	*fosite.DefaultClient
	name, uri, logo string
}

type documentEntry struct {
	client    *documentClient
	err       error
	expiresAt time.Time
}

type metadataDocuments struct {
	options MetadataDocumentOptions
	clients clientScopes
	now     func() time.Time

	mutex   sync.Mutex
	entries map[string]documentEntry
}

func newMetadataDocuments(options MetadataDocumentOptions, clients clientScopes) *metadataDocuments {
	if options.HTTPClient == nil {
		options.HTTPClient = PublicHTTPClient(documentFetchTimeout)
	}
	if options.CacheLifetime <= 0 {
		options.CacheLifetime = time.Hour
	}
	if options.MaxEntries <= 0 {
		options.MaxEntries = defaultDocumentsCache
	}
	return &metadataDocuments{options: options, clients: clients, now: time.Now, entries: map[string]documentEntry{}}
}

type redirectKey struct{}

// withRequestedRedirect remembers the redirect_uri of the request being
// parsed, so a loopback redirect on any port can be matched (RFC 8252).
func withRequestedRedirect(ctx context.Context, redirectURI string) context.Context {
	return context.WithValue(ctx, redirectKey{}, redirectURI)
}

// ResolveClient implements serverprovider.ClientResolver for https client ids.
func (documents *metadataDocuments) ResolveClient(ctx context.Context, id string) (fosite.Client, bool, error) {
	if !strings.HasPrefix(id, "https://") {
		return nil, false, nil
	}
	client, err := documents.get(ctx, id)
	if err != nil {
		return nil, true, err
	}
	requested, _ := ctx.Value(redirectKey{}).(string)
	return client.forRedirect(requested), true, nil
}

// forRedirect returns the client with the requested loopback redirect URI
// added when it matches a registered one on another port. fosite does this
// for 127.0.0.1 and [::1] but not for localhost, which native clients use.
func (client *documentClient) forRedirect(requested string) *documentClient {
	if requested == "" || slices.Contains(client.RedirectURIs, requested) {
		return client
	}
	parsed, err := url.Parse(requested)
	if err != nil || parsed.Scheme != "http" || !isLoopbackHost(parsed.Hostname()) {
		return client
	}
	for _, registered := range client.RedirectURIs {
		candidate, err := url.Parse(registered)
		if err == nil && candidate.Scheme == "http" && candidate.Hostname() == parsed.Hostname() &&
			candidate.Path == parsed.Path && candidate.RawQuery == parsed.RawQuery {
			copied := *client.DefaultClient
			copied.RedirectURIs = append(slices.Clone(client.RedirectURIs), requested)
			return &documentClient{DefaultClient: &copied, name: client.name, uri: client.uri, logo: client.logo}
		}
	}
	return client
}

func (documents *metadataDocuments) get(ctx context.Context, id string) (*documentClient, error) {
	now := documents.now()
	documents.mutex.Lock()
	entry, found := documents.entries[id]
	documents.mutex.Unlock()
	if found && now.Before(entry.expiresAt) {
		return entry.client, entry.err
	}
	client, lifetime, err := documents.fetch(ctx, id)
	if err != nil {
		lifetime = documentFailureLife
	}
	documents.mutex.Lock()
	defer documents.mutex.Unlock()
	if len(documents.entries) >= documents.options.MaxEntries {
		for key, old := range documents.entries {
			if !now.Before(old.expiresAt) || len(documents.entries) >= documents.options.MaxEntries {
				delete(documents.entries, key)
			}
		}
	}
	documents.entries[id] = documentEntry{client: client, err: err, expiresAt: now.Add(lifetime)}
	return client, err
}

// clientDocument is the part of a client metadata document this server reads.
type clientDocument struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	ClientURI               string   `json:"client_uri"`
	LogoURI                 string   `json:"logo_uri"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	ClientSecret            string   `json:"client_secret"`
}

func (documents *metadataDocuments) fetch(ctx context.Context, id string) (*documentClient, time.Duration, error) {
	address, err := url.Parse(id)
	if err != nil || address.Scheme != "https" || address.Host == "" || address.User != nil ||
		address.Fragment != "" || address.Path == "" || address.Path == "/" || strings.Contains(address.Path, "/.") {
		return nil, 0, errDocument.WithDebug("client_id is not a valid document URL")
	}
	if allowed := documents.options.AllowedHosts; len(allowed) > 0 && !slices.Contains(allowed, address.Hostname()) {
		return nil, 0, errDocument.WithDebug("document host is not allowed")
	}
	ctx, cancel := context.WithTimeout(ctx, documentFetchTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return nil, 0, errDocument.WithWrap(err)
	}
	request.Header.Set("Accept", "application/json")
	response, err := documents.options.HTTPClient.Do(request)
	if err != nil {
		return nil, 0, errDocument.WithWrap(err).WithDebug(err.Error())
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, 0, errDocument.WithDebug("document answered " + strconv.Itoa(response.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDocumentBytes+1))
	if err != nil || len(body) > maxDocumentBytes {
		return nil, 0, errDocument.WithDebug("document is too large or unreadable")
	}
	var document clientDocument
	if err := json.Unmarshal(body, &document); err != nil {
		return nil, 0, errDocument.WithDebug("document is not JSON")
	}
	client, err := documents.newClient(id, document)
	if err != nil {
		return nil, 0, err
	}
	return client, documents.lifetime(response.Header.Get("Cache-Control")), nil
}

func (documents *metadataDocuments) newClient(id string, document clientDocument) (*documentClient, error) {
	switch {
	case document.ClientID != id:
		return nil, errDocument.WithDebug("client_id in the document differs from its URL")
	case document.ClientSecret != "":
		return nil, errDocument.WithDebug("a document must not contain a client secret")
	case document.TokenEndpointAuthMethod != "" && document.TokenEndpointAuthMethod != authMethodNone:
		return nil, errDocument.WithDebug("only token_endpoint_auth_method none is supported")
	case len(document.RedirectURIs) == 0 || len(document.RedirectURIs) > maxRedirectURIs:
		return nil, errDocument.WithDebug("redirect_uris must have one to ten entries")
	}
	for _, redirectURI := range document.RedirectURIs {
		if !validRedirectURI(redirectURI) {
			return nil, errDocument.WithDebug("invalid redirect URI")
		}
	}
	grantTypes := document.GrantTypes
	if len(grantTypes) == 0 {
		grantTypes = []string{grantAuthorizationCode, grantRefreshToken}
	}
	for _, grantType := range grantTypes {
		if grantType != grantAuthorizationCode && grantType != grantRefreshToken {
			return nil, errDocument.WithDebug("unsupported grant type " + grantType)
		}
	}
	if len(document.ResponseTypes) > 0 && !slices.Equal(document.ResponseTypes, []string{"code"}) {
		return nil, errDocument.WithDebug("only response type code is supported")
	}
	name := document.ClientName
	if len(name) > maxClientNameBytes {
		name = name[:maxClientNameBytes]
	}
	return &documentClient{
		DefaultClient: &fosite.DefaultClient{
			ID:            id,
			RedirectURIs:  document.RedirectURIs,
			GrantTypes:    grantTypes,
			ResponseTypes: []string{"code"},
			Scopes:        documents.clients.scopes,
			Audience:      documents.clients.audience,
			Public:        true,
		},
		name: name,
		uri:  httpsOrEmpty(document.ClientURI),
		logo: httpsOrEmpty(document.LogoURI),
	}, nil
}

func (documents *metadataDocuments) lifetime(cacheControl string) time.Duration {
	for _, directive := range strings.Split(cacheControl, ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(directive), "=")
		if strings.EqualFold(name, "max-age") {
			if seconds, err := strconv.Atoi(value); err == nil {
				return min(max(time.Duration(seconds)*time.Second, minDocumentCacheLife), maxDocumentCacheLife)
			}
		}
	}
	return documents.options.CacheLifetime
}

func httpsOrEmpty(raw string) string {
	if parsed, err := url.Parse(raw); err == nil && parsed.Scheme == "https" && parsed.Host != "" {
		return raw
	}
	return ""
}

// PublicHTTPClient returns an HTTP client for URLs that clients control: it
// connects only to public unicast addresses, ignores proxy settings and
// does not follow redirects, so a document URL cannot reach internal
// services (SSRF).
func PublicHTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout: timeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip, err := netip.ParseAddr(host)
			if err != nil || !IsPublicAddress(ip) {
				return fmt.Errorf("address %s is not public", host)
			}
			return nil
		},
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   timeout,
			ResponseHeaderTimeout: timeout,
			MaxIdleConns:          10,
			IdleConnTimeout:       time.Minute,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirects are not followed")
		},
	}
}

var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), // NAT64 can reach IPv4 private space
	netip.MustParsePrefix("2001:db8::/32"),
}

// IsPublicAddress reports whether ip is a public unicast address.
func IsPublicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() ||
		ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	for _, prefix := range nonPublicPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}
