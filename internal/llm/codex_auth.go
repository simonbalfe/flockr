package llm

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	chatGPTDefaultIssuer   = "https://auth.openai.com"
	chatGPTDynamicClientID = "dynamic_agent_client"
	chatGPTAgentName       = "Flockr"
	chatGPTRedirectURI     = "http://127.0.0.1:1455/auth/callback"
	chatGPTResource        = "https://api.openai.com/v1"
	chatGPTDirectScope     = "chatgpt.tokens.use.direct"
	chatGPTScope           = "openid profile email offline_access resource.invoke " + chatGPTDirectScope
	chatGPTPendingTTL      = 10 * time.Minute
	chatGPTExpiryMargin    = 3 * time.Minute
	chatGPTUserAgent       = "Flockr/1.0"
)

var (
	ErrChatGPTNotSignedIn  = errors.New("ChatGPT is not connected: Sign in with ChatGPT in Integrations")
	ErrChatGPTPlanDisabled = errors.New("ChatGPT plan use is not enabled: Sign in with ChatGPT in Integrations and allow plan use")

	chatGPTSafeCode = regexp.MustCompile(`^[a-z0-9_]{1,80}$`)
)

type chatGPTCredentials struct {
	HostID       string   `json:"ext_agent_host_id"`
	ClientID     string   `json:"client_id,omitempty"`
	Issuer       string   `json:"issuer,omitempty"`
	Subject      string   `json:"subject,omitempty"`
	Email        string   `json:"email,omitempty"`
	AccessToken  string   `json:"access_token,omitempty"`
	RefreshToken string   `json:"refresh_token,omitempty"`
	ExpiresAt    int64    `json:"expires_at,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	Welcomed     bool     `json:"welcomed,omitempty"`
}

func (c chatGPTCredentials) planEnabled() bool {
	return slices.Contains(c.Scopes, chatGPTDirectScope)
}

func (c chatGPTCredentials) signedIn() bool {
	return c.RefreshToken != "" && c.planEnabled()
}

func (c *chatGPTCredentials) clearTokens() {
	c.AccessToken = ""
	c.RefreshToken = ""
	c.ExpiresAt = 0
}

type chatGPTPending struct {
	state    string
	nonce    string
	verifier string
	clientID string
	fresh    bool
	expires  time.Time
}

type ChatGPTStatus struct {
	Connected bool
	Pending   bool
	Message   string
}

type chatGPTTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

type chatGPTIdentity struct {
	Subject string
	Email   string
}

func ChatGPTAuthPath() string {
	if p := strings.TrimSpace(os.Getenv("FLOCKR_CHATGPT_AUTH_PATH")); p != "" {
		return p
	}
	return filepath.Join(stateDir(), "chatgpt-auth.json")
}

func (c *CodexClient) issuer() string {
	if strings.TrimSpace(c.Issuer) != "" {
		return strings.TrimRight(c.Issuer, "/")
	}
	return chatGPTDefaultIssuer
}

func (c *CodexClient) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *CodexClient) load() (chatGPTCredentials, error) {
	data, err := os.ReadFile(c.AuthPath)
	if errors.Is(err, fs.ErrNotExist) {
		return chatGPTCredentials{}, nil
	}
	if err != nil {
		return chatGPTCredentials{}, fmt.Errorf("read ChatGPT credentials: %w", err)
	}
	var creds chatGPTCredentials
	if err := json.Unmarshal(data, &creds); err != nil {
		return chatGPTCredentials{}, errors.New("read ChatGPT credentials: file is not valid JSON")
	}
	return creds, nil
}

func (c *CodexClient) save(creds chatGPTCredentials) error {
	dir := filepath.Dir(c.AuthPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create ChatGPT credentials directory: %w", err)
	}
	data, err := json.Marshal(creds)
	if err != nil {
		return fmt.Errorf("encode ChatGPT credentials: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".chatgpt-auth-*")
	if err != nil {
		return fmt.Errorf("write ChatGPT credentials: %w", err)
	}
	defer os.Remove(tmp.Name())
	err = errors.Join(tmp.Chmod(0o600), writeAndSync(tmp, data), tmp.Close())
	if err != nil {
		return fmt.Errorf("write ChatGPT credentials: %w", err)
	}
	if err := os.Rename(tmp.Name(), c.AuthPath); err != nil {
		return fmt.Errorf("commit ChatGPT credentials: %w", err)
	}
	return nil
}

func writeAndSync(f *os.File, data []byte) error {
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.Sync()
}

func (c *CodexClient) Status() ChatGPTStatus {
	creds, err := c.load()
	if err != nil {
		return ChatGPTStatus{Message: "Saved ChatGPT sign-in could not be read"}
	}
	if creds.signedIn() {
		return ChatGPTStatus{Connected: true}
	}
	c.pendingMu.Lock()
	pending := c.pending != nil && c.now().Before(c.pending.expires)
	c.pendingMu.Unlock()
	st := ChatGPTStatus{Pending: pending}
	if len(creds.Scopes) > 0 && !creds.planEnabled() {
		st.Message = "ChatGPT plan use is not enabled"
	}
	return st
}

func randomURLValue() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func (c *CodexClient) callTimeout() time.Duration {
	if c.CallTimeout > 0 {
		return c.CallTimeout
	}
	return 30 * time.Second
}

func (c *CodexClient) StartSignIn(newAccount bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	creds, err := c.load()
	if err != nil {
		return "", err
	}
	if creds.HostID == "" {
		creds.HostID = "urn:uuid:" + uuid.NewString()
		if err := c.save(creds); err != nil {
			return "", err
		}
	}

	var values [3]string
	for i := range values {
		if values[i], err = randomURLValue(); err != nil {
			return "", fmt.Errorf("start ChatGPT sign-in: %w", err)
		}
	}
	pending := &chatGPTPending{
		state:    values[0],
		nonce:    values[1],
		verifier: values[2],
		clientID: creds.ClientID,
		fresh:    newAccount,
		expires:  c.now().Add(chatGPTPendingTTL),
	}
	if newAccount {
		pending.clientID = ""
	}
	challenge := sha256.Sum256([]byte(pending.verifier))
	q := url.Values{
		"ext_agent_host_id":     {creds.HostID},
		"response_type":         {"code"},
		"redirect_uri":          {chatGPTRedirectURI},
		"scope":                 {chatGPTScope},
		"resource":              {chatGPTResource},
		"state":                 {pending.state},
		"nonce":                 {pending.nonce},
		"code_challenge_method": {"S256"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
	}
	if pending.clientID == "" {
		q.Set("client_id", chatGPTDynamicClientID)
		q.Set("agent_name_hint", chatGPTAgentName)
	} else {
		q.Set("client_id", creds.ClientID)
		if creds.Email != "" {
			q.Set("login_hint", creds.Email)
		}
		if len(creds.Scopes) > 0 && !creds.planEnabled() {
			q.Set("prompt", "consent")
		}
	}

	c.pendingMu.Lock()
	c.pending = pending
	c.pendingMu.Unlock()
	return c.issuer() + "/api/accounts/authorize?" + q.Encode(), nil
}

func (c *CodexClient) takePending(state string) (chatGPTPending, error) {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	if c.pending == nil || !c.now().Before(c.pending.expires) {
		c.pending = nil
		return chatGPTPending{}, errors.New("this sign-in has expired or was already used; start again")
	}
	if state != c.pending.state {
		return chatGPTPending{}, errors.New("sign-in state does not match; paste the address from the latest sign-in")
	}
	pending := *c.pending
	c.pending = nil
	return pending, nil
}

func (c *CodexClient) CompleteSignIn(ctx context.Context, callbackURL string) (bool, error) {
	u, err := url.Parse(strings.TrimSpace(callbackURL))
	expected, _ := url.Parse(chatGPTRedirectURI)
	if err != nil || u.Scheme != expected.Scheme || u.Host != expected.Host || u.Path != expected.Path {
		return false, fmt.Errorf("paste the full address from the browser; it starts with %s", chatGPTRedirectURI)
	}
	q := u.Query()

	c.mu.Lock()
	defer c.mu.Unlock()

	pending, err := c.takePending(q.Get("state"))
	if err != nil {
		return false, err
	}
	if code := q.Get("error"); code != "" {
		if code == "access_denied" {
			return false, errors.New("ChatGPT sign-in was declined")
		}
		if !chatGPTSafeCode.MatchString(code) {
			code = "unknown_error"
		}
		return false, fmt.Errorf("ChatGPT sign-in failed: %s", code)
	}
	code := q.Get("code")
	if code == "" {
		return false, errors.New("the pasted address has no authorization code")
	}
	issued := strings.TrimSpace(q.Get("client_id"))
	clientID := pending.clientID
	if clientID == "" {
		if issued == "" || issued == chatGPTDynamicClientID {
			return false, errors.New("registration is incomplete: no client ID was issued")
		}
		clientID = issued
	} else if issued != "" && issued != clientID {
		return false, errors.New("the pasted address belongs to a different client registration")
	}

	current, err := c.load()
	if err != nil {
		return false, err
	}
	creds := current
	if pending.fresh {
		creds = chatGPTCredentials{HostID: current.HostID}
	}
	creds.ClientID = clientID
	if current.ClientID == "" {
		if err := c.save(creds); err != nil {
			return false, err
		}
	}

	ctx, cancel := context.WithTimeout(ctx, c.callTimeout())
	defer cancel()
	tokens, err := c.requestToken(ctx, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"code":          {code},
		"code_verifier": {pending.verifier},
		"redirect_uri":  {chatGPTRedirectURI},
		"resource":      {chatGPTResource},
	})
	if err != nil {
		var apiErr *ChatGPTError
		if errors.As(err, &apiErr) && apiErr.Code == "invalid_client" && (!pending.fresh || current.ClientID == "") {
			creds.ClientID, creds.Subject, creds.Email, creds.Scopes = "", "", "", nil
			if serr := c.save(creds); serr != nil {
				return false, serr
			}
		}
		return false, fmt.Errorf("exchange ChatGPT authorization code: %w", err)
	}
	identity, err := c.verifyIDToken(ctx, tokens.IDToken, clientID, pending.nonce)
	if err != nil {
		return false, fmt.Errorf("validate ChatGPT ID token: %w", err)
	}
	if pending.fresh && current.Subject == identity.Subject {
		creds.Welcomed = current.Welcomed
	}
	if creds.Subject != "" && creds.Subject != identity.Subject {
		return false, errors.New("signed in with a different ChatGPT account than the one registered")
	}
	creds.Issuer = c.issuer()
	creds.Subject = identity.Subject
	creds.Email = identity.Email
	creds.Scopes = strings.Fields(tokens.Scope)
	creds.clearTokens()
	if !creds.planEnabled() {
		if !pending.fresh || !current.signedIn() {
			if err := c.save(creds); err != nil {
				return false, err
			}
		}
		return false, ErrChatGPTPlanDisabled
	}
	if tokens.AccessToken == "" || tokens.RefreshToken == "" {
		return false, errors.New("ChatGPT token response is missing tokens")
	}
	creds.AccessToken = tokens.AccessToken
	creds.RefreshToken = tokens.RefreshToken
	creds.ExpiresAt = c.expiry(tokens.ExpiresIn)
	first := !creds.Welcomed
	creds.Welcomed = true
	if err := c.save(creds); err != nil {
		return false, err
	}
	return first, nil
}

func (c *CodexClient) expiry(seconds int64) int64 {
	if seconds <= 0 {
		seconds = 3600
	}
	return c.now().Add(time.Duration(seconds) * time.Second).Unix()
}

func (c *CodexClient) requestToken(ctx context.Context, form url.Values) (chatGPTTokenResponse, error) {
	var tokens chatGPTTokenResponse
	resp, err := c.postForm(ctx, c.issuer()+"/api/accounts/oauth/token", form)
	if err != nil {
		return tokens, fmt.Errorf("token request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		apiErr := parseChatGPTError(resp)
		apiErr.Message = ""
		return tokens, apiErr
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tokens); err != nil {
		return tokens, errors.New("token response is not valid JSON")
	}
	return tokens, nil
}

func (c *CodexClient) postForm(ctx context.Context, endpoint string, form url.Values) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", chatGPTUserAgent)
	return c.httpClient().Do(req)
}

func (c *CodexClient) getJSON(ctx context.Context, endpoint string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", chatGPTUserAgent)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func (c *CodexClient) verifyIDToken(ctx context.Context, raw, clientID, nonce string) (chatGPTIdentity, error) {
	var none chatGPTIdentity
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return none, errors.New("malformed token")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := decodeJWTPart(parts[0], &header); err != nil || header.Alg != "RS256" || header.Kid == "" {
		return none, errors.New("unsupported token header")
	}
	var keys struct {
		Keys []struct {
			Kid string `json:"kid"`
			Kty string `json:"kty"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := c.getJSON(ctx, c.issuer()+"/.well-known/jwks.json", &keys); err != nil {
		return none, fmt.Errorf("load signing keys: %w", err)
	}
	var public *rsa.PublicKey
	for _, key := range keys.Keys {
		if key.Kid != header.Kid || key.Kty != "RSA" {
			continue
		}
		n, nerr := base64.RawURLEncoding.DecodeString(key.N)
		e, eerr := base64.RawURLEncoding.DecodeString(key.E)
		if nerr != nil || eerr != nil {
			return none, errors.New("malformed signing key")
		}
		public = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	if public == nil {
		return none, errors.New("unknown signing key")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return none, errors.New("malformed signature")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(public, crypto.SHA256, digest[:], signature); err != nil {
		return none, errors.New("signature does not verify")
	}
	var claims struct {
		Issuer   string          `json:"iss"`
		Audience json.RawMessage `json:"aud"`
		Expires  float64         `json:"exp"`
		Nonce    string          `json:"nonce"`
		Subject  string          `json:"sub"`
		Email    string          `json:"email"`
	}
	if err := decodeJWTPart(parts[1], &claims); err != nil {
		return none, errors.New("malformed claims")
	}
	var audiences []string
	var audience string
	if json.Unmarshal(claims.Audience, &audience) == nil {
		audiences = []string{audience}
	} else if err := json.Unmarshal(claims.Audience, &audiences); err != nil {
		return none, errors.New("malformed audience")
	}
	switch {
	case claims.Issuer != c.issuer():
		return none, errors.New("wrong issuer")
	case !slices.Contains(audiences, clientID):
		return none, errors.New("wrong audience")
	case c.now().After(time.Unix(int64(claims.Expires), 0).Add(5 * time.Second)):
		return none, errors.New("token expired")
	case claims.Nonce != nonce:
		return none, errors.New("wrong nonce")
	case claims.Subject == "":
		return none, errors.New("missing subject")
	}
	return chatGPTIdentity{Subject: claims.Subject, Email: claims.Email}, nil
}

func decodeJWTPart(part string, out any) error {
	data, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func (c *CodexClient) accessToken(ctx context.Context, rejected string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	creds, err := c.load()
	if err != nil {
		return "", err
	}
	if !creds.signedIn() {
		return "", ErrChatGPTNotSignedIn
	}
	replaced := rejected != "" && creds.AccessToken != rejected
	fresh := rejected == "" && creds.ExpiresAt > c.now().Add(chatGPTExpiryMargin).Unix()
	if creds.AccessToken != "" && (replaced || fresh) {
		return creds.AccessToken, nil
	}

	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	tokens, err := c.requestToken(refreshCtx, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {creds.ClientID},
		"refresh_token": {creds.RefreshToken},
		"resource":      {chatGPTResource},
	})
	if err != nil {
		var apiErr *ChatGPTError
		if errors.As(err, &apiErr) {
			switch apiErr.Code {
			case "invalid_client":
				creds.ClientID, creds.Subject, creds.Email, creds.Scopes = "", "", "", nil
				fallthrough
			case "invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused":
				creds.clearTokens()
				if serr := c.save(creds); serr != nil {
					return "", serr
				}
				return "", ErrChatGPTNotSignedIn
			}
		}
		if rejected == "" && creds.AccessToken != "" && creds.ExpiresAt > c.now().Unix() {
			return creds.AccessToken, nil
		}
		return "", fmt.Errorf("refresh ChatGPT access token: %w", err)
	}
	if tokens.AccessToken == "" {
		return "", errors.New("refresh ChatGPT access token: response has no access token")
	}
	creds.AccessToken = tokens.AccessToken
	if tokens.RefreshToken != "" {
		creds.RefreshToken = tokens.RefreshToken
	}
	creds.ExpiresAt = c.expiry(tokens.ExpiresIn)
	if scopes := strings.Fields(tokens.Scope); len(scopes) > 0 {
		creds.Scopes = scopes
	}
	if !creds.planEnabled() {
		creds.clearTokens()
	}
	if err := c.save(creds); err != nil {
		return "", err
	}
	if !creds.planEnabled() {
		return "", ErrChatGPTPlanDisabled
	}
	return creds.AccessToken, nil
}

func (c *CodexClient) SignOut(ctx context.Context) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.pendingMu.Lock()
	c.pending = nil
	c.pendingMu.Unlock()

	creds, err := c.load()
	if err != nil {
		return false, err
	}
	confirmed := true
	if creds.RefreshToken != "" {
		revokeCtx, cancel := context.WithTimeout(ctx, c.callTimeout())
		defer cancel()
		confirmed = c.revoke(revokeCtx, creds) == nil
	}
	if creds.HostID == "" {
		return confirmed, nil
	}
	creds.clearTokens()
	creds.Scopes = nil
	if err := c.save(creds); err != nil {
		return false, err
	}
	return confirmed, nil
}

func (c *CodexClient) revoke(ctx context.Context, creds chatGPTCredentials) error {
	var lastErr error
	for attempt := range 3 {
		if attempt > 0 {
			delay := c.RetryDelay
			if delay == 0 {
				delay = time.Second
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay * time.Duration(attempt)):
			}
		}
		var discovery struct {
			RevocationEndpoint string `json:"revocation_endpoint"`
		}
		if lastErr = c.getJSON(ctx, c.issuer()+"/.well-known/openid-configuration", &discovery); lastErr != nil {
			continue
		}
		if !strings.HasPrefix(discovery.RevocationEndpoint, c.issuer()+"/") {
			return errors.New("revocation endpoint is missing or not on the issuer")
		}
		resp, err := c.postForm(ctx, discovery.RevocationEndpoint, url.Values{
			"token":           {creds.RefreshToken},
			"token_type_hint": {"refresh_token"},
			"client_id":       {creds.ClientID},
		})
		if err != nil {
			lastErr = err
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return nil
		}
		lastErr = fmt.Errorf("revocation returned status %d", resp.StatusCode)
		if resp.StatusCode < 500 {
			return lastErr
		}
	}
	return lastErr
}
