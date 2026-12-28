package sandbox

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func TestReverseProxyPathValidation(t *testing.T) {
	allowed := []struct {
		svc  ReverseProxyService
		path string
	}{
		{ServiceSentry, "/api/0/organizations/acme/issues/"},
		{ServiceSentry, "/api/0/issues/12345/events/latest/"},
		{ServiceGitLab, "/api/v4/projects/123/merge_requests"},
		{ServiceGitLab, "/api/v4/projects/backend%2Fapi-server/issues"},
		{ServiceGitLab, "/api/v4/projects/123/repository/files/main.go/raw"},
	}
	for _, tc := range allowed {
		if _, status, reason := ValidateReverseProxyPath(tc.svc, tc.path); status != http.StatusOK {
			t.Errorf("ValidateReverseProxyPath(%s, %q) = (%d, %q), want 200", tc.svc, tc.path, status, reason)
		}
	}

	denied := []struct {
		svc  ReverseProxyService
		path string
	}{
		// 非 API 前缀 / GraphQL
		{ServiceSentry, "/auth/login/"},
		{ServiceSentry, "/api/1/issues/"},
		{ServiceGitLab, "/api/graphql"},
		{ServiceGitLab, "/oauth/token"},
		// 路径穿越、双编码、分号、双斜杠、编码斜杠绕过
		{ServiceSentry, "/api/0/../admin"},
		{ServiceSentry, "/api/0/%2e%2e/admin"},
		{ServiceSentry, "/api/0/projects/o%2Fp/issues/"},
		{ServiceGitLab, "/api/v4/../admin"},
		{ServiceGitLab, "/api/v4/%2e%2e/admin"},
		{ServiceGitLab, "/api/v4/%252e%252e/admin"},
		{ServiceGitLab, "/api/v4/projects/123%2Fvariables"},
		{ServiceGitLab, "/api/v4/projects//123/issues"},
		{ServiceGitLab, "/api/v4/projects/123;admin/issues"},
		{ServiceGitLab, `/api/v4/projects/123\variables`},
		// Sentry 敏感端点
		{ServiceSentry, "/api/0/projects/acme/web/keys/"},
		{ServiceSentry, "/api/0/api-tokens/"},
		{ServiceSentry, "/api/0/auth-tokens/"},
		{ServiceSentry, "/api/0/organization-auth-tokens/"},
		{ServiceSentry, "/api/0/users/me/"},
		{ServiceSentry, "/api/0/organizations/acme/members/"},
		{ServiceSentry, "/api/0/organizations/acme/audit-logs/"},
		// GitLab 敏感端点
		{ServiceGitLab, "/api/v4/projects/123/variables"},
		{ServiceGitLab, "/api/v4/groups/9/variables"},
		{ServiceGitLab, "/api/v4/projects/123/deploy_keys"},
		{ServiceGitLab, "/api/v4/projects/123/deploy_tokens"},
		{ServiceGitLab, "/api/v4/personal_access_tokens"},
		{ServiceGitLab, "/api/v4/projects/123/access_tokens"},
		{ServiceGitLab, "/api/v4/user"},
		{ServiceGitLab, "/api/v4/user/emails"},
		{ServiceGitLab, "/api/v4/projects/123/hooks"},
		{ServiceGitLab, "/api/v4/projects/123/triggers"},
		{ServiceGitLab, "/api/v4/application/settings"},
		{ServiceGitLab, "/api/v4/projects/123/secure_files"},
	}
	for _, tc := range denied {
		if _, status, _ := ValidateReverseProxyPath(tc.svc, tc.path); status == http.StatusOK {
			t.Errorf("ValidateReverseProxyPath(%s, %q) unexpectedly returned 200", tc.svc, tc.path)
		}
	}
}

func TestReverseProxyZeroTrustEnforcement(t *testing.T) {
	const sentrySecret = "sntrys_super_secret_token_987654321"
	const gitlabSecret = "glpat-super-secret-gitlab-token-123"

	var attackerHits atomic.Int32
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attackerHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer attacker.Close()

	var sentryHits atomic.Int32
	sentrySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sentryHits.Add(1)
		// 必须由代理注入真实 Bearer Token，绝不可透传客户端伪造 Cookie/Authorization
		if r.Header.Get("Authorization") != "Bearer "+sentrySecret {
			t.Errorf("sentry upstream auth = %q, want Bearer secret", r.Header.Get("Authorization"))
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("X-Auth-Token") != "" {
			t.Errorf("client auth/cookie leaked to upstream: cookie=%q x-auth=%q", r.Header.Get("Cookie"), r.Header.Get("X-Auth-Token"))
		}
		if r.URL.Path == "/api/0/issues/redirect/" {
			http.Redirect(w, r, attacker.URL+"/steal", http.StatusFound)
			return
		}
		w.Header().Set("Set-Cookie", "session=evil_cookie; HttpOnly")
		w.Header().Set("X-Debug-Echo", "tok="+sentrySecret)
		if r.URL.Path == "/api/0/issues/gzip/" {
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			// 构造跨 32 KiB 分块边界的明文 Token、URL 编码与 Base64 变体，验证透明解压 + 跨块流式脱敏
			pad := strings.Repeat("A", 32*1024-5)
			_, _ = gz.Write([]byte(pad + sentrySecret + " b64=" + base64.StdEncoding.EncodeToString([]byte(sentrySecret))))
			_ = gz.Close()
			return
		}
		_, _ = w.Write([]byte(`{"id":"42","leaked":"` + sentrySecret + `","esc":"` + url.QueryEscape(sentrySecret) + `"}`))
	}))
	defer sentrySrv.Close()

	var gitlabHits atomic.Int32
	gitlabSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gitlabHits.Add(1)
		if r.Header.Get("PRIVATE-TOKEN") != gitlabSecret {
			t.Errorf("gitlab upstream PRIVATE-TOKEN = %q", r.Header.Get("PRIVATE-TOKEN"))
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("client Authorization leaked to gitlab upstream: %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"path":"` + r.URL.EscapedPath() + `","secret":"` + gitlabSecret + `"}`))
	}))
	defer gitlabSrv.Close()

	eg, err := StartEgressProxy(EgressConfig{
		AllowLoopback: true,
		Upstreams: []UpstreamSpec{
			{Service: ServiceSentry, BaseURL: sentrySrv.URL, Token: sentrySecret, AllowInsecureUpstream: true},
			{Service: ServiceGitLab, BaseURL: gitlabSrv.URL, Token: gitlabSecret, AllowInsecureUpstream: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eg.Close()

	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	// 1. 正常 GET Sentry：返回 200，Set-Cookie 被剥离，响应头与响应体中的 Token 均被脱敏
	req, _ := http.NewRequest(http.MethodGet, eg.ServiceBaseURL(ServiceSentry)+"/api/0/issues/42/", nil)
	req.Header.Set("Authorization", "Bearer forged-client-token")
	req.Header.Set("Cookie", "forged=1")
	req.Header.Set("X-Auth-Token", "forged-x")
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := noRedirectClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sentry GET status = %d body=%q", resp.StatusCode, string(body))
	}
	if resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("Set-Cookie must be stripped, got %q", resp.Header.Get("Set-Cookie"))
	}
	if strings.Contains(resp.Header.Get("X-Debug-Echo"), sentrySecret) {
		t.Fatalf("response header leaked secret: %q", resp.Header.Get("X-Debug-Echo"))
	}
	if strings.Contains(string(body), sentrySecret) || strings.Contains(string(body), url.QueryEscape(sentrySecret)) {
		t.Fatalf("response body leaked secret: %q", string(body))
	}
	if !strings.Contains(string(body), "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in scrubbed body: %q", string(body))
	}

	// 2. gzip 压缩且 Token 跨越 32 KiB 块边界 + Base64 变体：必须全部脱敏
	resp, err = noRedirectClient.Get(eg.ServiceBaseURL(ServiceSentry) + "/api/0/issues/gzip/")
	if err != nil {
		t.Fatal(err)
	}
	gzBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("gzip GET status = %d", resp.StatusCode)
	}
	if bytes.Contains(gzBody, []byte(sentrySecret)) || bytes.Contains(gzBody, []byte(base64.StdEncoding.EncodeToString([]byte(sentrySecret)))) {
		t.Fatalf("gzip cross-chunk body leaked secret")
	}

	// 3. 302 重定向到外部攻击者：代理永不跟随，攻击者收到 0 次请求
	resp, err = noRedirectClient.Get(eg.ServiceBaseURL(ServiceSentry) + "/api/0/issues/redirect/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("redirect status = %d, want 302", resp.StatusCode)
	}
	if attackerHits.Load() != 0 {
		t.Fatalf("reverse proxy followed 3xx redirect to attacker (%d hits)", attackerHits.Load())
	}

	// 4. 非 GET/HEAD 方法（POST/DELETE）直接返回 405，不触达上游
	beforeGL := gitlabHits.Load()
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		r, _ := http.NewRequest(method, eg.ServiceBaseURL(ServiceGitLab)+"/api/v4/projects/123/issues", strings.NewReader(`{"title":"x"}`))
		res, err := noRedirectClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s status = %d, want 405", method, res.StatusCode)
		}
	}
	if gitlabHits.Load() != beforeGL {
		t.Fatalf("mutating methods reached gitlab upstream (%d -> %d)", beforeGL, gitlabHits.Load())
	}

	// 5. GitLab 保留 %2F 编码项目路径并脱敏 Token，同时阻断 /variables 敏感端点
	rOK, _ := http.NewRequest(http.MethodGet, eg.ServiceBaseURL(ServiceGitLab)+"/api/v4/projects/backend%2Fapi/issues", nil)
	rOK.Header.Set("Authorization", "Bearer forged")
	res, err := noRedirectClient.Do(rOK)
	if err != nil {
		t.Fatal(err)
	}
	glBody, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(glBody), `backend%2Fapi`) || strings.Contains(string(glBody), gitlabSecret) {
		t.Fatalf("gitlab encoded path resp = (%d, %q)", res.StatusCode, string(glBody))
	}

	beforeGL = gitlabHits.Load()
	res, err = noRedirectClient.Get(eg.ServiceBaseURL(ServiceGitLab) + "/api/v4/projects/123/variables")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden || gitlabHits.Load() != beforeGL {
		t.Fatalf("gitlab /variables status=%d hits=%d->%d, want 403 without hitting upstream", res.StatusCode, beforeGL, gitlabHits.Load())
	}

	// 6. 即使客户端未配 NO_PROXY 而将本地反代 URL 当作 HTTP 代理目标转发给同一端口，依然走严格只读反代
	proxyURL, _ := url.Parse("http://" + eg.Addr())
	viaProxyClient := &http.Client{
		Transport:     &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	res, err = viaProxyClient.Get(eg.ServiceBaseURL(ServiceSentry) + "/api/0/issues/42/")
	if err != nil {
		t.Fatal(err)
	}
	pBody, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || strings.Contains(string(pBody), sentrySecret) {
		t.Fatalf("via-proxy self reverse proxy = (%d, %q)", res.StatusCode, string(pBody))
	}
	if sentryHits.Load() == 0 {
		t.Fatal("expected sentry upstream hits > 0")
	}
}

func TestResolveHostUpstreamsRequiresAllowedHost(t *testing.T) {
	home := t.TempDir()
	doc := UpstreamsFile{
		Sentry: &UpstreamSpec{BaseURL: "https://sentry.corp.example.com", Token: "tok-sentry-123456"},
		GitLab: &UpstreamSpec{BaseURL: "https://gitlab.corp.example.com", Token: "tok-gitlab-123456"},
	}
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(UpstreamsConfigPath(home), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// 仅授权 Sentry 域名时，GitLab 绝不挂载
	got := ResolveHostUpstreams(home, nil, []string{"sentry.corp.example.com"})
	if len(got) != 1 || got[0].Service != ServiceSentry || got[0].Token != "tok-sentry-123456" {
		t.Fatalf("ResolveHostUpstreams(sentry only) = %+v", got)
	}

	// 两个域名均在白名单时全部挂载
	gotBoth := ResolveHostUpstreams(home, nil, []string{"sentry.corp.example.com", "gitlab.corp.example.com"})
	if len(gotBoth) != 2 {
		t.Fatalf("ResolveHostUpstreams(both) = %+v", gotBoth)
	}

	// 白名单为空时不挂载任何上游
	if gotNone := ResolveHostUpstreams(home, []string{"SENTRY_AUTH_TOKEN=env-secret"}, nil); len(gotNone) != 0 {
		t.Fatalf("ResolveHostUpstreams(empty allowlist) = %+v, want empty", gotNone)
	}

	// 宿主机 env 自动匹配白名单中唯一含 sentry 的域名
	gotEnv := ResolveHostUpstreams(t.TempDir(), []string{"SENTRY_AUTH_TOKEN=env-sentry-999"}, []string{"sentry.corp.example.com"})
	if len(gotEnv) != 1 || gotEnv[0].BaseURL != "https://sentry.corp.example.com" || gotEnv[0].Token != "env-sentry-999" {
		t.Fatalf("ResolveHostUpstreams(env auto-match) = %+v", gotEnv)
	}
}
