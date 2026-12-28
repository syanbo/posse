package sandbox

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"posse/internal/agent"
)

// ReverseProxyService 标识受支持的零信任只读反向代理上游类型（Phase 4：仅 REST 协议的 Sentry 与 GitLab）。
type ReverseProxyService string

const (
	ServiceSentry ReverseProxyService = "sentry"
	ServiceGitLab ReverseProxyService = "gitlab"
)

// UpstreamSpec 描述单个只读反向代理上游的连接与宿主机凭据配置。
// Token 仅在宿主机侧由代理进程持有并动态注入，绝不进入沙箱子进程环境变量。
type UpstreamSpec struct {
	Service               ReverseProxyService `json:"service,omitempty"`
	BaseURL               string              `json:"baseUrl"`            // 如 https://sentry.corp.laoyuegou.com
	Token                 string              `json:"token,omitempty"`    // 真实 Bearer / PRIVATE-TOKEN
	TokenEnv              string              `json:"tokenEnv,omitempty"` // 可选：从宿主机环境变量名读取 Token
	AllowInsecureUpstream bool                `json:"-"`                  // 仅单测开启：允许 http:// 测试上游
}

// UpstreamsFile 对应 $POSSE_HOME/sandbox-upstreams.json（0600），用于将 Sentry/GitLab 凭据外移出终端环境。
type UpstreamsFile struct {
	Sentry *UpstreamSpec `json:"sentry,omitempty"`
	GitLab *UpstreamSpec `json:"gitlab,omitempty"`
}

// UpstreamsConfigPath 返回沙箱只读反代上游配置文件路径（$POSSE_HOME/sandbox-upstreams.json）。
func UpstreamsConfigPath(home string) string {
	return filepath.Join(home, "sandbox-upstreams.json")
}

// LoadUpstreamsFile 读取 $POSSE_HOME/sandbox-upstreams.json；文件不存在时返回 (zero, false, nil)。
func LoadUpstreamsFile(home string) (UpstreamsFile, bool, error) {
	home = strings.TrimSpace(home)
	if home == "" {
		return UpstreamsFile{}, false, nil
	}
	raw, err := os.ReadFile(UpstreamsConfigPath(home))
	if errors.Is(err, os.ErrNotExist) {
		return UpstreamsFile{}, false, nil
	}
	if err != nil {
		return UpstreamsFile{}, false, err
	}
	var doc UpstreamsFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		return UpstreamsFile{}, false, err
	}
	return doc, true, nil
}

// ResolveHostUpstreams 从 $POSSE_HOME/sandbox-upstreams.json 与宿主机环境解析可用的 Sentry/GitLab 只读反代上游。
// 硬约束：上游主机名必须同时显式出现在角色的 allowedHosts（readOnlyHosts）白名单中，未授权主机绝不挂载。
func ResolveHostUpstreams(home string, environ []string, allowedHosts []string) []UpstreamSpec {
	normAllowed := normalizeAllowedHosts(allowedHosts)
	if len(normAllowed) == 0 {
		return nil
	}
	envMap := make(map[string]string, len(environ))
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if ok && k != "" {
			envMap[k] = strings.TrimSpace(v)
		}
	}
	fileCfg, _, _ := LoadUpstreamsFile(home)

	var out []UpstreamSpec
	if spec, ok := resolveSingleUpstream(ServiceSentry, fileCfg.Sentry, envMap, normAllowed); ok {
		out = append(out, spec)
	}
	if spec, ok := resolveSingleUpstream(ServiceGitLab, fileCfg.GitLab, envMap, normAllowed); ok {
		out = append(out, spec)
	}
	return out
}

func resolveSingleUpstream(svc ReverseProxyService, fileSpec *UpstreamSpec, envMap map[string]string, allowedHosts []string) (UpstreamSpec, bool) {
	var baseURL, token string
	if fileSpec != nil {
		baseURL = strings.TrimSpace(fileSpec.BaseURL)
		token = strings.TrimSpace(fileSpec.Token)
		if token == "" && strings.TrimSpace(fileSpec.TokenEnv) != "" {
			token = envMap[strings.TrimSpace(fileSpec.TokenEnv)]
		}
	}
	switch svc {
	case ServiceSentry:
		if token == "" {
			token = envMap["SENTRY_AUTH_TOKEN"]
		}
		if baseURL == "" {
			baseURL = firstNonEmpty(envMap["SENTRY_URL"], envMap["SENTRY_BASE_URL"])
		}
		if baseURL == "" {
			if h := uniqueMatchingAllowedHost(allowedHosts, "sentry"); h != "" {
				baseURL = "https://" + h
			}
		}
	case ServiceGitLab:
		if token == "" {
			token = firstNonEmpty(envMap["GITLAB_TOKEN"], envMap["GITLAB_PRIVATE_TOKEN"])
		}
		if baseURL == "" {
			baseURL = firstNonEmpty(envMap["GITLAB_URL"], envMap["GITLAB_HOST"])
			if baseURL != "" && !strings.Contains(baseURL, "://") {
				baseURL = "https://" + baseURL
			}
		}
		if baseURL == "" {
			if h := uniqueMatchingAllowedHost(allowedHosts, "gitlab"); h != "" {
				baseURL = "https://" + h
			}
		}
	default:
		return UpstreamSpec{}, false
	}
	if baseURL == "" || token == "" {
		return UpstreamSpec{}, false
	}
	u, err := parseAndValidateUpstreamURL(baseURL, false, false)
	if err != nil {
		return UpstreamSpec{}, false
	}
	hostPort := upstreamHostPort(u)
	if _, _, ok := AllowedEgressTarget(hostPort, allowedHosts, false); !ok {
		return UpstreamSpec{}, false
	}
	return UpstreamSpec{
		Service: svc,
		BaseURL: u.Scheme + "://" + u.Host,
		Token:   token,
	}, true
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func uniqueMatchingAllowedHost(allowedHosts []string, keyword string) string {
	var matched string
	for _, h := range allowedHosts {
		hostOnly, _, _ := strings.Cut(h, ":")
		if strings.Contains(hostOnly, keyword) {
			if matched != "" && matched != h {
				// 命中多个候选域名时不猜测，要求显式配置 BaseURL
				return ""
			}
			matched = h
		}
	}
	return matched
}

type compiledUpstream struct {
	service ReverseProxyService
	baseURL *url.URL
	host    string
	port    string
	token   string
	secrets [][]byte
}

func compileUpstreams(specs []UpstreamSpec, allowedHosts []string, allowLoopback bool) (map[ReverseProxyService]*compiledUpstream, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	out := make(map[ReverseProxyService]*compiledUpstream, len(specs))
	for _, spec := range specs {
		svc := ReverseProxyService(strings.ToLower(strings.TrimSpace(string(spec.Service))))
		if svc != ServiceSentry && svc != ServiceGitLab {
			return nil, fmt.Errorf("unsupported reverse proxy service %q", spec.Service)
		}
		token := strings.TrimSpace(spec.Token)
		if token == "" {
			return nil, fmt.Errorf("reverse proxy service %q requires non-empty token", svc)
		}
		u, err := parseAndValidateUpstreamURL(spec.BaseURL, spec.AllowInsecureUpstream, allowLoopback)
		if err != nil {
			return nil, fmt.Errorf("reverse proxy service %q: %w", svc, err)
		}
		hostPort := upstreamHostPort(u)
		h, port, err := net.SplitHostPort(hostPort)
		if err != nil {
			return nil, fmt.Errorf("reverse proxy service %q invalid host %q", svc, hostPort)
		}
		// 非回环测试上游必须同样落在 allowedHosts 白名单内，防止借反代配置绕过域名白名单。
		if !allowLoopback || net.ParseIP(h) == nil || !net.ParseIP(h).IsLoopback() {
			if _, _, ok := AllowedEgressTarget(hostPort, allowedHosts, spec.AllowInsecureUpstream); !ok {
				return nil, fmt.Errorf("reverse proxy service %q host %q is not in allowedHosts", svc, hostPort)
			}
		}
		out[svc] = &compiledUpstream{
			service: svc,
			baseURL: u,
			host:    strings.ToLower(h),
			port:    port,
			token:   token,
			secrets: buildSecretNeedles(token),
		}
	}
	return out, nil
}

func parseAndValidateUpstreamURL(raw string, allowHTTP, allowLoopback bool) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("empty upstream baseUrl")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse baseUrl: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(allowHTTP && scheme == "http") {
		return nil, fmt.Errorf("upstream baseUrl scheme must be https (got %q)", u.Scheme)
	}
	if u.User != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("invalid upstream baseUrl %q", raw)
	}
	if u.Path != "" && u.Path != "/" {
		return nil, fmt.Errorf("upstream baseUrl must not include path %q", u.Path)
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" && !isValidTCPPort(port) {
		return nil, fmt.Errorf("invalid upstream port %q", port)
	}
	if ip := net.ParseIP(host); ip != nil {
		if !(allowLoopback && ip.IsLoopback()) {
			return nil, fmt.Errorf("IP literal upstream %q is forbidden", host)
		}
	} else if !isStrictDomainName(host) {
		return nil, fmt.Errorf("invalid upstream hostname %q", host)
	}
	u.Scheme = scheme
	u.Path = ""
	u.RawPath = ""
	return u, nil
}

func upstreamHostPort(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		if u.Scheme == "http" {
			port = "80"
		} else {
			port = "443"
		}
	}
	return net.JoinHostPort(host, port)
}

func buildSecretNeedles(token string) [][]byte {
	if len(token) < 6 {
		return nil
	}
	cands := []string{
		token,
		url.QueryEscape(token),
		base64.StdEncoding.EncodeToString([]byte(token)),
		base64.RawStdEncoding.EncodeToString([]byte(token)),
	}
	seen := map[string]bool{}
	var out [][]byte
	for _, c := range cands {
		if len(c) < 6 || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, []byte(c))
	}
	return out
}

// sentryDeniedSegments 覆盖 Sentry REST API 中的凭据、DSN 密钥、成员与审计敏感端点。
var sentryDeniedSegments = map[string]bool{
	"keys":                     true,
	"auth-tokens":              true,
	"api-tokens":               true,
	"user-tokens":              true,
	"organization-auth-tokens": true,
	"internal":                 true,
	"users":                    true,
	"me":                       true,
	"members":                  true,
	"audit-logs":               true,
	"relay":                    true,
}

// gitlabDeniedSegments 覆盖 GitLab REST API 中的 CI 变量、部署密钥、访问令牌、Webhook 与管理敏感端点。
var gitlabDeniedSegments = map[string]bool{
	"variables":              true,
	"deploy_keys":            true,
	"deploy_tokens":          true,
	"personal_access_tokens": true,
	"project_access_tokens":  true,
	"group_access_tokens":    true,
	"access_tokens":          true,
	"impersonation_tokens":   true,
	"feed_token":             true,
	"runners_token":          true,
	"ssh_keys":               true,
	"gpg_keys":               true,
	"keys":                   true,
	"user":                   true,
	"admin":                  true,
	"application":            true,
	"hooks":                  true,
	"triggers":               true,
	"runners":                true,
	"protected_environments": true,
	"secure_files":           true,
}

// ValidateReverseProxyPath 校验只读反向代理请求路径：
// 1. 拒绝路径穿越、编码点号/双编码/反斜杠/分号/空字节/重复斜杠；
// 2. 强校验服务级 API 路径前缀白名单（Sentry: /api/0/，GitLab: /api/v4/）；
// 3. 在解码后的所有路径段上执行敏感路径黑名单检查。
func ValidateReverseProxyPath(service ReverseProxyService, rawSubPath string) (cleanForwardPath string, status int, reason string) {
	if rawSubPath == "" || !strings.HasPrefix(rawSubPath, "/") {
		return "", http.StatusBadRequest, "invalid request path"
	}
	lowRaw := strings.ToLower(rawSubPath)
	// 拒绝双编码(%25)、编码点(%2e)、编码反斜杠(%5c)、NUL(%00)、矩阵参数(;)、反斜杠与双斜杠
	for _, bad := range []string{"%25", "%2e", "%5c", "%00", ";", "\\", "//"} {
		if strings.Contains(lowRaw, bad) {
			return "", http.StatusBadRequest, "forbidden path encoding or traversal syntax"
		}
	}
	if service == ServiceSentry && strings.Contains(lowRaw, "%2f") {
		return "", http.StatusBadRequest, "encoded slash is not allowed for Sentry API"
	}

	decoded, err := url.PathUnescape(rawSubPath)
	if err != nil {
		return "", http.StatusBadRequest, "malformed percent-encoding in path"
	}
	if strings.ContainsAny(decoded, "\x00\\;\r\n") || strings.Contains(decoded, "//") {
		return "", http.StatusBadRequest, "invalid characters in decoded path"
	}
	// 严格校验规范化等价：任何 .. 或 . 段都会导致 clean != decoded 并直接拒掉
	hadTrailingSlash := len(decoded) > 1 && strings.HasSuffix(decoded, "/")
	cleaned := path.Clean(decoded)
	if hadTrailingSlash && cleaned != "/" {
		cleaned += "/"
	}
	if cleaned != decoded {
		return "", http.StatusBadRequest, "non-canonical path rejected"
	}

	lowDecoded := strings.ToLower(decoded)
	var denied map[string]bool
	switch service {
	case ServiceSentry:
		if !strings.HasPrefix(lowDecoded, "/api/0/") {
			return "", http.StatusForbidden, "Sentry reverse proxy only allows /api/0/ endpoints"
		}
		denied = sentryDeniedSegments
	case ServiceGitLab:
		if !strings.HasPrefix(lowDecoded, "/api/v4/") {
			return "", http.StatusForbidden, "GitLab reverse proxy only allows /api/v4/ endpoints"
		}
		denied = gitlabDeniedSegments
	default:
		return "", http.StatusForbidden, "unknown reverse proxy service"
	}

	// 同时检查原始段与解码后拆分的全部段（兼容 GitLab %2F 命名空间项目 ID，同时防止 123%2Fvariables 绕过）
	for _, seg := range strings.Split(strings.Trim(lowDecoded, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", http.StatusBadRequest, "invalid path segment"
		}
		if denied[seg] {
			return "", http.StatusForbidden, fmt.Sprintf("sensitive endpoint %q is blocked by Posse read-only proxy", seg)
		}
	}
	return rawSubPath, http.StatusOK, ""
}

// ActiveServices 返回当前出站网关已启用的只读反向代理服务列表（按固定顺序）。
func (p *EgressProxy) ActiveServices() []ReverseProxyService {
	if p == nil || len(p.upstreams) == 0 {
		return nil
	}
	var out []ReverseProxyService
	for _, svc := range []ReverseProxyService{ServiceSentry, ServiceGitLab} {
		if _, ok := p.upstreams[svc]; ok {
			out = append(out, svc)
		}
	}
	return out
}

// ServiceBaseURL 返回指定服务在本次沙箱调用中的本地明文反向代理基准地址（如 http://127.0.0.1:<port>/sentry）。
func (p *EgressProxy) ServiceBaseURL(svc ReverseProxyService) string {
	if p == nil || p.Port() == 0 {
		return ""
	}
	if _, ok := p.upstreams[svc]; !ok {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d/%s", p.Port(), svc)
}

func (p *EgressProxy) handleReverseProxy(w http.ResponseWriter, r *http.Request) {
	// 1. 严格仅允许 GET / HEAD
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "only GET and HEAD are allowed on Posse read-only reverse proxy", http.StatusMethodNotAllowed)
		return
	}
	// 提取原始请求路径（优先 EscapedPath，保留 %2F/%2E 供严格路径校验拦截）
	rawPath := r.URL.EscapedPath()
	if rawPath == "" {
		rawPath = r.URL.Path
	}
	var svc ReverseProxyService
	var rawSub string
	switch {
	case strings.HasPrefix(rawPath, "/sentry/"):
		svc = ServiceSentry
		rawSub = strings.TrimPrefix(rawPath, "/sentry")
	case strings.HasPrefix(rawPath, "/gitlab/"):
		svc = ServiceGitLab
		rawSub = strings.TrimPrefix(rawPath, "/gitlab")
	default:
		http.Error(w, "unknown Posse reverse proxy route", http.StatusNotFound)
		return
	}
	up, ok := p.upstreams[svc]
	if !ok {
		http.Error(w, fmt.Sprintf("reverse proxy service %q is not enabled for this bot", svc), http.StatusForbidden)
		return
	}

	forwardSub, status, reason := ValidateReverseProxyPath(svc, rawSub)
	if status != http.StatusOK {
		http.Error(w, reason, status)
		return
	}

	// 2. 构造上游请求：固定上游 Host，剥离客户端自带认证/Cookie/Accept-Encoding，服务端注入真实 Token
	targetURL := &url.URL{
		Scheme:   up.baseURL.Scheme,
		Host:     up.baseURL.Host,
		RawQuery: r.URL.RawQuery,
	}
	unescapedPath, err := url.PathUnescape(forwardSub)
	if err != nil {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	targetURL.Path = unescapedPath
	if forwardSub != unescapedPath {
		targetURL.RawPath = forwardSub
	}

	outReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL.String(), nil)
	if err != nil {
		http.Error(w, "build upstream request failed", http.StatusBadRequest)
		return
	}
	outReq.Host = up.baseURL.Host
	for k, vals := range r.Header {
		if isStrippedClientHeader(k) {
			continue
		}
		for _, v := range vals {
			outReq.Header.Add(k, v)
		}
	}
	switch svc {
	case ServiceSentry:
		outReq.Header.Set("Authorization", "Bearer "+up.token)
	case ServiceGitLab:
		outReq.Header.Set("PRIVATE-TOKEN", up.token)
	}

	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return p.dialTarget(ctx, up.host, up.port)
		},
		DisableKeepAlives: true,
		// 保持 Go 默认透明解压 gzip，确保响应体脱敏器始终看到明文字节流。
		DisableCompression: false,
	}
	defer tr.CloseIdleConnections()

	// 3. 永不自动跟随 3xx 重定向（防 3xx 跳转偷 Token），将 3xx 原样交回客户端重新经白名单校验。
	client := &http.Client{
		Transport: tr,
		Timeout:   p.dialTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(outReq)
	if err != nil {
		http.Error(w, "upstream reverse proxy request failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	// 4. 剥离响应 Set-Cookie、认证头与 Content-Length（脱敏可能改变字节长度），流式脱敏后写回客户端。
	for k, vals := range resp.Header {
		if isStrippedResponseHeader(k) {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, scrubString(v, up.secrets))
		}
	}
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return
	}
	_ = copyScrubbed(w, resp.Body, up.secrets)
}

func isStrippedClientHeader(k string) bool {
	switch strings.ToLower(k) {
	case "host", "authorization", "cookie", "private-token", "x-private-token", "x-auth-token", "x-api-key", "x-gitlab-token",
		"proxy-connection", "proxy-authorization", "proxy-authenticate", "connection", "keep-alive", "te", "trailer", "transfer-encoding", "upgrade",
		"accept-encoding": // 剥离客户端 Accept-Encoding，由 Go Transport 透明解压以便响应体脱敏
		return true
	default:
		return false
	}
}

func isStrippedResponseHeader(k string) bool {
	switch strings.ToLower(k) {
	case "set-cookie", "authorization", "private-token", "x-private-token", "x-gitlab-token",
		"connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade",
		"content-length", "content-encoding":
		return true
	default:
		return false
	}
}

var redactedBytes = []byte("[REDACTED]")

func scrubString(s string, secrets [][]byte) string {
	if len(secrets) == 0 || s == "" {
		return s
	}
	b := []byte(s)
	for _, sec := range secrets {
		if bytes.Contains(b, sec) {
			b = bytes.ReplaceAll(b, sec, redactedBytes)
		}
	}
	return string(b)
}

// copyScrubbed 以固定内存窗口流式替换响应体中的全部凭据字面量及编码变体，
// 保留 maxSecretLen-1 字节跨块重叠区，确保跨 chunk 边界切分的 Token 同样被完整脱敏。
func copyScrubbed(dst io.Writer, src io.Reader, secrets [][]byte) error {
	if len(secrets) == 0 {
		_, err := io.Copy(dst, src)
		return err
	}
	maxLen := 0
	for _, sec := range secrets {
		if len(sec) > maxLen {
			maxLen = len(sec)
		}
	}
	if maxLen <= 0 {
		_, err := io.Copy(dst, src)
		return err
	}
	overlap := maxLen - 1
	chunkSize := 32 * 1024
	if chunkSize < maxLen*2 {
		chunkSize = maxLen * 2
	}
	readBuf := make([]byte, chunkSize)
	var carry []byte

	replaceAll := func(in []byte) []byte {
		out := in
		for _, sec := range secrets {
			if bytes.Contains(out, sec) {
				out = bytes.ReplaceAll(out, sec, redactedBytes)
			}
		}
		return out
	}

	for {
		n, rerr := src.Read(readBuf)
		if n > 0 {
			combined := make([]byte, len(carry)+n)
			copy(combined, carry)
			copy(combined[len(carry):], readBuf[:n])
			scrubbed := replaceAll(combined)
			if rerr == nil && overlap > 0 && len(scrubbed) > overlap {
				flushLen := len(scrubbed) - overlap
				if _, werr := dst.Write(scrubbed[:flushLen]); werr != nil {
					return werr
				}
				carry = slices.Clone(scrubbed[flushLen:])
			} else if rerr == nil {
				carry = scrubbed
			} else {
				if _, werr := dst.Write(scrubbed); werr != nil {
					return werr
				}
				carry = nil
			}
		}
		if rerr != nil {
			if len(carry) > 0 {
				if _, werr := dst.Write(replaceAll(carry)); werr != nil {
					return werr
				}
			}
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return rerr
		}
	}
}

// FilteredEnvWithEgressServices 在白名单清洗与出站代理变量之外，注入本次调用启用的只读反向代理本地地址；
// 同时设 NO_PROXY=127.0.0.1,localhost 让沙箱内 curl/python 直连本地反代端口（其他回环端口仍被 Seatbelt 内核封死）。
func FilteredEnvWithEgressServices(base []string, home, scratchDir string, egressPort int, serviceURLs map[ReverseProxyService]string) []string {
	out := FilteredEnv(base, home, scratchDir)
	if egressPort > 0 && egressPort <= 65535 {
		proxyURL := fmt.Sprintf("http://127.0.0.1:%d", egressPort)
		noProxy := ""
		if len(serviceURLs) > 0 {
			noProxy = "127.0.0.1,localhost"
		}
		out = append(out,
			"HTTP_PROXY="+proxyURL,
			"HTTPS_PROXY="+proxyURL,
			"ALL_PROXY="+proxyURL,
			"http_proxy="+proxyURL,
			"https_proxy="+proxyURL,
			"all_proxy="+proxyURL,
			"NO_PROXY="+noProxy,
			"no_proxy="+noProxy,
		)
	}
	if u := serviceURLs[ServiceSentry]; u != "" {
		out = append(out, "POSSE_SENTRY_PROXY_URL="+u)
	}
	if u := serviceURLs[ServiceGitLab]; u != "" {
		out = append(out, "POSSE_GITLAB_PROXY_URL="+u)
	}
	return out
}

// DefaultReadOnlyScrubEnvVars 复用 agent 包的只读终端环境清洗 SSOT 清单（P0-4）。
func DefaultReadOnlyScrubEnvVars() []string {
	return agent.ReadOnlyScrubEnvVars("")
}

// HasConfiguredUpstream 报告 $POSSE_HOME/sandbox-upstreams.json 是否已配置了指定服务的独立凭据（供终端启动时决定是否一并清洗对应宿主 env）。
func HasConfiguredUpstream(home string, svc ReverseProxyService) bool {
	doc, ok, err := LoadUpstreamsFile(home)
	if err != nil || !ok {
		return false
	}
	switch svc {
	case ServiceSentry:
		return doc.Sentry != nil && strings.TrimSpace(doc.Sentry.BaseURL) != "" && strings.TrimSpace(doc.Sentry.Token) != ""
	case ServiceGitLab:
		return doc.GitLab != nil && strings.TrimSpace(doc.GitLab.BaseURL) != "" && strings.TrimSpace(doc.GitLab.Token) != ""
	default:
		return false
	}
}
