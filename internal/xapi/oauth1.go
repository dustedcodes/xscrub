package xapi

import (
	"context"
	"crypto/fips140"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // G505: OAuth 1.0a only defines HMAC-SHA1 signatures, so X accepts nothing else.
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dustedcodes/xscrub/internal/purge"
)

// errOAuth1FIPS explains why OAuth 1.0a can't be used in FIPS 140-only mode.
var errOAuth1FIPS = errors.New(`OAuth 1.0a needs HMAC-SHA1, which FIPS 140-only mode forbids; use "xscrub login" (OAuth 2.0) instead`)

// Credentials are the OAuth 1.0a user-context keys from the X developer
// portal: the app's API key and secret, plus the access token and secret
// generated for your own account.
type Credentials struct {
	ConsumerKey    string
	ConsumerSecret string
	AccessToken    string
	AccessSecret   string
}

// Authorize signs the request with OAuth 1.0a.
func (c Credentials) Authorize(_ context.Context, req *http.Request) error {
	h, err := c.authHeader(req.Method, req.URL, rand.Text(), time.Now().Unix())
	if err != nil {
		return fmt.Errorf("%w: %w", purge.ErrFatal, err)
	}
	req.Header.Set("Authorization", h)
	return nil
}

// authHeader builds the OAuth 1.0a Authorization header for a request
// without a form body.
func (c Credentials) authHeader(method string, u *url.URL, nonce string, timestamp int64) (string, error) {
	oauth := map[string]string{
		"oauth_consumer_key":     c.ConsumerKey,
		"oauth_nonce":            nonce,
		"oauth_signature_method": "HMAC-SHA1",
		"oauth_timestamp":        strconv.FormatInt(timestamp, 10),
		"oauth_token":            c.AccessToken,
		"oauth_version":          "1.0",
	}
	params := url.Values{}
	for k, vs := range u.Query() {
		params[k] = append(params[k], vs...)
	}
	for k, v := range oauth {
		params.Set(k, v)
	}
	sig, err := sign(signatureBase(method, u, params), c.ConsumerSecret, c.AccessSecret)
	if err != nil {
		return "", err
	}
	oauth["oauth_signature"] = sig

	keys := make([]string, 0, len(oauth))
	for k := range oauth {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = escape(k) + `="` + escape(oauth[k]) + `"`
	}
	return "OAuth " + strings.Join(parts, ", "), nil
}

func signatureBase(method string, u *url.URL, params url.Values) string {
	type pair struct{ k, v string }
	var pairs []pair
	for k, vs := range params {
		for _, v := range vs {
			pairs = append(pairs, pair{escape(k), escape(v)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	encoded := make([]string, len(pairs))
	for i, p := range pairs {
		encoded[i] = p.k + "=" + p.v
	}
	base := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + u.EscapedPath()
	return strings.ToUpper(method) + "&" + escape(base) + "&" + escape(strings.Join(encoded, "&"))
}

// sign computes the HMAC-SHA1 signature. In FIPS 140-only mode it returns an
// error instead of letting crypto/hmac panic.
func sign(base, consumerSecret, tokenSecret string) (string, error) {
	if fips140.Enforced() {
		return "", errOAuth1FIPS
	}
	mac := hmac.New(sha1.New, []byte(escape(consumerSecret)+"&"+escape(tokenSecret)))
	mac.Write([]byte(base))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}

// escape is RFC 3986 percent-encoding, as OAuth 1.0a requires.
func escape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}
