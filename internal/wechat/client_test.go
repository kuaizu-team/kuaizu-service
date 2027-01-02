package wechat

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripperFunc func(req *http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func jsonResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestMsgSecCheckIncludesOpenID(t *testing.T) {
	client := NewClientWithConfig("test-appid", "test-secret")
	client.httpClient = &http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/cgi-bin/stable_token":
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				assert.JSONEq(t, `{
					"grant_type":"client_credential",
					"appid":"test-appid",
					"secret":"test-secret"
				}`, string(body))

				return jsonResponse(`{"access_token":"token-123","expires_in":7200}`), nil
			case "/wxa/msg_sec_check":
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)

				assert.JSONEq(t, `{
					"openid":"openid-123",
					"content":"hello world",
					"scene":1,
					"version":2
				}`, string(body))

				return jsonResponse(`{"errcode":0,"errmsg":"ok","result":{"suggest":"pass","label":0}}`), nil
			default:
				t.Fatalf("unexpected path: %s", req.URL.Path)
				return nil, nil
			}
		}),
	}

	err := client.MsgSecCheck(context.Background(), "openid-123", "hello world")
	require.NoError(t, err)
}

func TestMsgSecCheckReturnsBlockedError(t *testing.T) {
	client := NewClientWithConfig("test-appid", "test-secret")
	client.httpClient = &http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/cgi-bin/stable_token":
				return jsonResponse(`{"access_token":"token-123","expires_in":7200}`), nil
			case "/wxa/msg_sec_check":
				return jsonResponse(`{"errcode":0,"errmsg":"ok","result":{"suggest":"risky","label":10001}}`), nil
			default:
				t.Fatalf("unexpected path: %s", req.URL.Path)
				return nil, nil
			}
		}),
	}

	err := client.MsgSecCheck(context.Background(), "openid-123", "hello world")
	require.ErrorIs(t, err, ErrContentBlocked)
}

func TestGetPhoneNumberRefreshesTokenOnInvalidCredential(t *testing.T) {
	client := NewClientWithConfig("test-appid", "test-secret")
	var tokenReqs int
	var phoneReqs int
	client.httpClient = &http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/cgi-bin/stable_token":
				tokenReqs++
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				if tokenReqs == 1 {
					assert.JSONEq(t, `{
						"grant_type":"client_credential",
						"appid":"test-appid",
						"secret":"test-secret"
					}`, string(body))
					return jsonResponse(`{"access_token":"old-token","expires_in":7200}`), nil
				}

				assert.JSONEq(t, `{
					"grant_type":"client_credential",
					"appid":"test-appid",
					"secret":"test-secret",
					"force_refresh":true
				}`, string(body))
				return jsonResponse(`{"access_token":"new-token","expires_in":7200}`), nil
			case "/wxa/business/getuserphonenumber":
				phoneReqs++
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				assert.JSONEq(t, `{"code":"phone-code-123"}`, string(body))

				if phoneReqs == 1 {
					assert.Equal(t, "old-token", req.URL.Query().Get("access_token"))
					return jsonResponse(`{"errcode":40001,"errmsg":"invalid credential"}`), nil
				}

				assert.Equal(t, "new-token", req.URL.Query().Get("access_token"))
				return jsonResponse(`{
					"errcode":0,
					"errmsg":"ok",
					"phone_info":{"purePhoneNumber":"13800138000"}
				}`), nil
			default:
				t.Fatalf("unexpected path: %s", req.URL.Path)
				return nil, nil
			}
		}),
	}

	phone, err := client.GetPhoneNumber("phone-code-123")
	require.NoError(t, err)
	assert.Equal(t, "13800138000", phone)
	assert.Equal(t, 2, tokenReqs)
	assert.Equal(t, 2, phoneReqs)
}

func TestGenerateURLLinkTokenDeadline(t *testing.T) {
	for _, stage := range []string{"initial", "refresh", "waiting"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client := NewClientWithConfig("test-app", "test-secret")
				client.httpClient.Transport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					if req.URL.Path == "/wxa/generate_urllink" {
						return jsonResponse(`{"errcode":42001}`), nil
					}
					select {
					case <-req.Context().Done():
						return nil, req.Context().Err()
					case <-time.After(5 * time.Second):
						return jsonResponse(`{"access_token":"new","expires_in":7200}`), nil
					}
				})
				switch stage {
				case "refresh":
					client.token, client.tokenExp = "old", time.Now().Add(time.Hour)
				case "waiting":
					// Another caller owns the token lock and should finish unaffected.
					var owner sync.WaitGroup
					defer owner.Wait()
					owner.Go(func() {
						token, err := client.GetAccessToken()
						assert.NoError(t, err)
						assert.Equal(t, "new", token)
					})
					synctest.Wait()
				}

				start := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				_, err := client.GenerateURLLink(ctx, URLLinkRequest{
					Path: "pages/schedule/schedule", ExpireType: 1, ExpireInterval: 7,
				})
				require.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Equal(t, 3*time.Second, time.Since(start))
			})
		})
	}
}

func TestGenerateURLLinkUsesPublishedCustomerServicePage(t *testing.T) {
	client := NewClientWithConfig("test-appid", "test-secret")
	client.httpClient = &http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/cgi-bin/stable_token":
				return jsonResponse(`{"access_token":"token-123","expires_in":7200}`), nil
			case "/wxa/generate_urllink":
				assert.Equal(t, "token-123", req.URL.Query().Get("access_token"))
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				assert.JSONEq(t, `{
					"path":"/pages/contact-servicePPL/contact-servicePPL",
					"expire_type":1,
					"expire_interval":30,
					"env_version":"release"
				}`, string(body))
				return jsonResponse(`{"errcode":0,"errmsg":"ok","url_link":"https://wxaurl.cn/test-ticket"}`), nil
			default:
				t.Fatalf("unexpected path: %s", req.URL.Path)
				return nil, nil
			}
		}),
	}

	url, err := client.GenerateURLLink(context.Background(), URLLinkRequest{
		Path:           "/pages/contact-servicePPL/contact-servicePPL",
		ExpireType:     1,
		ExpireInterval: 30,
		EnvVersion:     "release",
	})
	require.NoError(t, err)
	assert.Equal(t, "https://wxaurl.cn/test-ticket", url)
}

func TestGenerateURLLinkPreservesQuerySeparators(t *testing.T) {
	client := NewClientWithConfig("test-appid", "test-secret")
	client.httpClient = &http.Client{
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/cgi-bin/stable_token":
				return jsonResponse(`{"access_token":"token-123","expires_in":7200}`), nil
			case "/wxa/generate_urllink":
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				assert.Contains(t, string(body), `"query":"id=402&source=2"`)
				assert.NotContains(t, string(body), `\u0026`)
				return jsonResponse(`{"errcode":0,"errmsg":"ok","url_link":"https://wxaurl.cn/project-ticket"}`), nil
			default:
				t.Fatalf("unexpected path: %s", req.URL.Path)
				return nil, nil
			}
		}),
	}

	url, err := client.GenerateURLLink(context.Background(), URLLinkRequest{
		Path:           "/pages/project-detail/project-detail",
		Query:          "id=402&source=2",
		ExpireType:     1,
		ExpireInterval: 30,
		EnvVersion:     "release",
	})
	require.NoError(t, err)
	assert.Equal(t, "https://wxaurl.cn/project-ticket", url)
}
