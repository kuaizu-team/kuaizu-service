package wechat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"golang.org/x/sync/semaphore"
)

// Code2SessionResponse is the response from WeChat code2session API
type Code2SessionResponse struct {
	OpenID     string `json:"openid"`
	SessionKey string `json:"session_key"`
	UnionID    string `json:"unionid,omitempty"`
	ErrCode    int    `json:"errcode,omitempty"`
	ErrMsg     string `json:"errmsg,omitempty"`
}

type accessTokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
	ErrCode     int    `json:"errcode,omitempty"`
	ErrMsg      string `json:"errmsg,omitempty"`
}

type stableTokenRequest struct {
	GrantType    string `json:"grant_type"`
	AppID        string `json:"appid"`
	Secret       string `json:"secret"`
	ForceRefresh bool   `json:"force_refresh,omitempty"`
}

type PhoneInfo struct {
	PhoneNumber     string `json:"phoneNumber"`
	PurePhoneNumber string `json:"purePhoneNumber"`
	CountryCode     string `json:"countryCode"`
}

type getPhoneNumberResponse struct {
	ErrCode   int        `json:"errcode,omitempty"`
	ErrMsg    string     `json:"errmsg,omitempty"`
	PhoneInfo *PhoneInfo `json:"phone_info,omitempty"`
}

type msgSecCheckRequest struct {
	OpenID  string `json:"openid,omitempty"`
	Content string `json:"content"`
	Scene   int    `json:"scene,omitempty"`
	Version int    `json:"version,omitempty"`
}

type msgSecCheckResponse struct {
	ErrCode int    `json:"errcode,omitempty"`
	ErrMsg  string `json:"errmsg,omitempty"`
	Result  *struct {
		Suggest string `json:"suggest,omitempty"`
		Label   int    `json:"label,omitempty"`
	} `json:"result,omitempty"`
}

// URLLinkRequest describes a WeChat Mini Program URL Link target.
type URLLinkRequest struct {
	Path           string `json:"path,omitempty"`
	Query          string `json:"query,omitempty"`
	ExpireType     int    `json:"expire_type"`
	ExpireInterval int    `json:"expire_interval,omitempty"`
	ExpireTime     int64  `json:"expire_time,omitempty"`
	EnvVersion     string `json:"env_version,omitempty"`
}

type urlLinkResponse struct {
	ErrCode int    `json:"errcode,omitempty"`
	ErrMsg  string `json:"errmsg,omitempty"`
	URLLink string `json:"url_link,omitempty"`
}

// ErrContentBlocked indicates WeChat rejected the submitted content.
var ErrContentBlocked = errors.New("wechat content audit rejected")

// APIError represents an error response from WeChat.
type APIError struct {
	ErrCode int
	ErrMsg  string
}

func (e APIError) Error() string {
	return fmt.Sprintf("wechat api error: %d - %s", e.ErrCode, e.ErrMsg)
}

// Client is a WeChat Mini Program API client
type Client struct {
	appID      string
	appSecret  string
	httpClient *http.Client
	tokenLock  *semaphore.Weighted
	token      string
	tokenExp   time.Time
}

func isAccessTokenInvalidCode(code int) bool {
	return code == 40001 || code == 42001
}

// NewClient creates a new WeChat client from environment variables
func NewClient() *Client {
	return NewClientWithConfig(os.Getenv("WECHAT_APPID"), os.Getenv("WECHAT_SECRET"))
}

// NewClientWithConfig creates a new WeChat client with explicit config
func NewClientWithConfig(appID, appSecret string) *Client {
	return &Client{
		appID:     appID,
		appSecret: appSecret,
		tokenLock: semaphore.NewWeighted(1),
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// Code2Session exchanges the login code for openid and session_key
// https://developers.weixin.qq.com/miniprogram/dev/OpenApiDoc/user-login/code2Session.html
func (c *Client) Code2Session(code string) (*Code2SessionResponse, error) {
	if c.appID == "" || c.appSecret == "" {
		return nil, fmt.Errorf("WECHAT_APPID or WECHAT_SECRET not configured")
	}

	url := fmt.Sprintf(
		"https://api.weixin.qq.com/sns/jscode2session?appid=%s&secret=%s&js_code=%s&grant_type=authorization_code",
		c.appID, c.appSecret, code,
	)

	resp, err := c.httpClient.Get(url)
	if err != nil {
		return nil, fmt.Errorf("request wechat api: %w", err)
	}
	defer resp.Body.Close()

	var result Code2SessionResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}

	// Check for WeChat API errors
	if result.ErrCode != 0 {
		return nil, APIError{ErrCode: result.ErrCode, ErrMsg: result.ErrMsg}
	}

	if result.OpenID == "" {
		return nil, fmt.Errorf("wechat api returned empty openid")
	}

	return &result, nil
}

// GetAccessToken retrieves (and caches) the WeChat access_token.
// It uses stable_token so token refreshes remain valid when multiple processes share the same app secret.
// https://developers.weixin.qq.com/miniprogram/dev/OpenApiDoc/mp-access-token/getStableAccessToken.html
func (c *Client) GetAccessToken() (string, error) {
	return c.getAccessToken(context.Background(), false)
}

func (c *Client) refreshAccessToken() (string, error) {
	return c.getAccessToken(context.Background(), true)
}

func (c *Client) getAccessToken(ctx context.Context, forceRefresh bool) (string, error) {
	if c.appID == "" || c.appSecret == "" {
		return "", fmt.Errorf("WECHAT_APPID or WECHAT_SECRET not configured")
	}

	if err := c.tokenLock.Acquire(ctx, 1); err != nil {
		return "", err
	}
	defer c.tokenLock.Release(1)

	if !forceRefresh && c.token != "" && time.Now().Before(c.tokenExp.Add(-5*time.Minute)) {
		token := c.token
		return token, nil
	}

	reqBody, err := json.Marshal(stableTokenRequest{
		GrantType:    "client_credential",
		AppID:        c.appID,
		Secret:       c.appSecret,
		ForceRefresh: forceRefresh,
	})
	if err != nil {
		return "", fmt.Errorf("marshal stable token request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.weixin.qq.com/cgi-bin/stable_token", bytes.NewReader(reqBody))
	if err != nil {
		return "", fmt.Errorf("create access token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("request access token: %w", err)
	}
	defer resp.Body.Close()

	var result accessTokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("decode access token response: %w", err)
	}
	if result.ErrCode != 0 {
		return "", APIError{ErrCode: result.ErrCode, ErrMsg: result.ErrMsg}
	}
	if result.AccessToken == "" || result.ExpiresIn == 0 {
		return "", fmt.Errorf("wechat api returned empty access token")
	}

	exp := time.Now().Add(time.Duration(result.ExpiresIn) * time.Second)
	c.token = result.AccessToken
	c.tokenExp = exp

	return result.AccessToken, nil
}

// GetPhoneNumber exchanges phoneCode for the user's phone number
// https://developers.weixin.qq.com/miniprogram/dev/OpenApiDoc/user-info/phone-number/getPhoneNumber.html
func (c *Client) GetPhoneNumber(code string) (string, error) {
	if code == "" {
		return "", fmt.Errorf("phone code is empty")
	}

	body, err := json.Marshal(map[string]string{"code": code})
	if err != nil {
		return "", fmt.Errorf("marshal phone code: %w", err)
	}

	var result getPhoneNumberResponse
	for attempt := 0; attempt < 2; attempt++ {
		accessToken, err := c.GetAccessToken()
		if err != nil {
			return "", err
		}

		url := fmt.Sprintf(
			"https://api.weixin.qq.com/wxa/business/getuserphonenumber?access_token=%s",
			accessToken,
		)

		req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return "", fmt.Errorf("create phone request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return "", fmt.Errorf("request phone number: %w", err)
		}
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			resp.Body.Close()
			return "", fmt.Errorf("decode phone response: %w", err)
		}
		resp.Body.Close()

		if isAccessTokenInvalidCode(result.ErrCode) && attempt == 0 {
			if _, err := c.refreshAccessToken(); err != nil {
				return "", fmt.Errorf("refresh access token: %w", err)
			}
			continue
		}
		break
	}
	if result.ErrCode != 0 {
		return "", APIError{ErrCode: result.ErrCode, ErrMsg: result.ErrMsg}
	}
	if result.PhoneInfo == nil {
		return "", fmt.Errorf("wechat api returned empty phone info")
	}

	phone := result.PhoneInfo.PurePhoneNumber
	if phone == "" {
		phone = result.PhoneInfo.PhoneNumber
	}
	if phone == "" {
		return "", fmt.Errorf("wechat api returned empty phone number")
	}

	return phone, nil
}

// GenerateURLLink creates an HTTPS URL Link for an already-published Mini Program page.
// https://developers.weixin.qq.com/miniprogram/dev/server/API/qrcode-link/url-link/api_generateurllink.html
func (c *Client) GenerateURLLink(ctx context.Context, input URLLinkRequest) (string, error) {
	if input.Path == "" {
		return "", fmt.Errorf("url link path is empty")
	}
	if input.ExpireType == 1 {
		if input.ExpireInterval < 1 || input.ExpireInterval > 30 {
			return "", fmt.Errorf("url link expire interval must be between 1 and 30 days")
		}
	} else if input.ExpireTime == 0 {
		return "", fmt.Errorf("url link expire time is required when expire type is 0")
	}
	if input.EnvVersion == "" {
		input.EnvVersion = "release"
	}

	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	// WeChat validates query against its raw URL-query grammar. Go's default
	// json.Marshal HTML-escapes '&' as "\u0026", which WeChat rejects with
	// errcode 40212 when the query contains more than one parameter.
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(input); err != nil {
		return "", fmt.Errorf("marshal url link request: %w", err)
	}
	bodyBytes := body.Bytes()

	var result urlLinkResponse
	for attempt := 0; attempt < 2; attempt++ {
		accessToken, err := c.getAccessToken(ctx, false)
		if err != nil {
			return "", fmt.Errorf("get access token: %w", err)
		}
		url := fmt.Sprintf("https://api.weixin.qq.com/wxa/generate_urllink?access_token=%s", accessToken)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
		if err != nil {
			return "", fmt.Errorf("create url link request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return "", fmt.Errorf("request url link: %w", err)
		}
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			resp.Body.Close()
			return "", fmt.Errorf("decode url link response: %w", err)
		}
		resp.Body.Close()

		if isAccessTokenInvalidCode(result.ErrCode) && attempt == 0 {
			if _, err := c.getAccessToken(ctx, true); err != nil {
				return "", fmt.Errorf("refresh access token: %w", err)
			}
			continue
		}
		break
	}
	if result.ErrCode != 0 {
		return "", APIError{ErrCode: result.ErrCode, ErrMsg: result.ErrMsg}
	}
	if result.URLLink == "" {
		return "", fmt.Errorf("wechat api returned empty url link")
	}
	return result.URLLink, nil
}

// MsgSecCheck checks whether text content is compliant.
// https://developers.weixin.qq.com/miniprogram/dev/OpenApiDoc/sec-center/sec-check/msgSecCheck.html
func (c *Client) MsgSecCheck(ctx context.Context, openID, content string) error {
	if openID == "" {
		return fmt.Errorf("openid is empty")
	}
	if content == "" {
		return fmt.Errorf("content is empty")
	}

	body, err := json.Marshal(msgSecCheckRequest{
		OpenID:  openID,
		Content: content,
		Scene:   1,
		Version: 2,
	})
	if err != nil {
		return fmt.Errorf("marshal msgSecCheck request: %w", err)
	}

	var result msgSecCheckResponse
	for attempt := 0; attempt < 2; attempt++ {
		accessToken, err := c.GetAccessToken()
		if err != nil {
			return fmt.Errorf("get access token: %w", err)
		}

		url := fmt.Sprintf("https://api.weixin.qq.com/wxa/msg_sec_check?access_token=%s", accessToken)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("create msgSecCheck request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return fmt.Errorf("request msgSecCheck: %w", err)
		}
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			resp.Body.Close()
			return fmt.Errorf("decode msgSecCheck response: %w", err)
		}
		resp.Body.Close()

		if isAccessTokenInvalidCode(result.ErrCode) && attempt == 0 {
			if _, err := c.refreshAccessToken(); err != nil {
				return fmt.Errorf("refresh access token: %w", err)
			}
			continue
		}
		break
	}

	if result.ErrCode != 0 {
		return APIError{ErrCode: result.ErrCode, ErrMsg: result.ErrMsg}
	}

	// 检查命中标签枚举值，100 正常；10001 广告；20001 时政；...
	if result.Result != nil && result.Result.Label > 100 {
		return ErrContentBlocked
	}

	return nil
}
