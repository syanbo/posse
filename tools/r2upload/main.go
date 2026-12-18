// Command r2upload 是零外部依赖的纯 Go Cloudflare R2（S3 兼容）并发上传工具：
// 支持批量并发 put、服务端 CopyObject（免重复上传同名大文件如 Posse.dmg）以及 barrier 阶段同步（确保资产全部落桶后再传清单）。
package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const emptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

type s3Client struct {
	bucket      string
	region      string
	endpoint    *url.URL
	accessKey   string
	secretKey   string
	httpClient  *http.Client
	maxAttempts int
	retryDelay  time.Duration
}

type batchOp struct {
	kind         string // "put" | "copy" | "barrier"
	key          string
	src          string // put: 本地文件路径；copy: 桶内源对象键
	contentType  string
	cacheControl string
}

func main() {
	if err := run(os.Args[1:], os.Stdin); err != nil {
		fmt.Fprintf(os.Stderr, "r2upload: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader) error {
	fs := flag.NewFlagSet("r2upload", flag.ContinueOnError)
	bucket := fs.String("bucket", cmp.Or(os.Getenv("R2_BUCKET"), "posse-updates"), "R2 bucket name")
	endpoint := fs.String("endpoint", os.Getenv("R2_ENDPOINT"), "S3 endpoint URL (defaults to https://$R2_ACCOUNT_ID.r2.cloudflarestorage.com)")
	region := fs.String("region", cmp.Or(os.Getenv("R2_REGION"), "auto"), "S3 region")
	concurrency := fs.Int("concurrency", 6, "max concurrent requests")
	check := fs.Bool("check", false, "verify credentials and bucket access via HEAD")
	batch := fs.Bool("batch", false, "read TSV operations (put/copy/barrier) from stdin")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	if *concurrency < 1 {
		*concurrency = 1
	}

	ep := strings.TrimRight(strings.TrimSpace(*endpoint), "/")
	if ep == "" {
		if acct := strings.TrimSpace(os.Getenv("R2_ACCOUNT_ID")); acct != "" {
			ep = "https://" + acct + ".r2.cloudflarestorage.com"
		}
	}
	accessKey := cmp.Or(strings.TrimSpace(os.Getenv("R2_ACCESS_KEY_ID")), strings.TrimSpace(os.Getenv("AWS_ACCESS_KEY_ID")))
	secretKey := cmp.Or(strings.TrimSpace(os.Getenv("R2_SECRET_ACCESS_KEY")), strings.TrimSpace(os.Getenv("AWS_SECRET_ACCESS_KEY")))

	client, err := newS3Client(*bucket, *region, ep, accessKey, secretKey)
	if err != nil {
		return err
	}
	ctx := context.Background()
	if *check {
		return client.headBucket(ctx)
	}
	if !*batch {
		return errors.New("specify --check or --batch")
	}
	ops, err := parseBatch(stdin)
	if err != nil {
		return err
	}
	return client.runBatch(ctx, ops, *concurrency)
}

func newS3Client(bucket, region, rawEndpoint, accessKey, secretKey string) (*s3Client, error) {
	if strings.TrimSpace(bucket) == "" {
		return nil, errors.New("missing R2 bucket")
	}
	if strings.TrimSpace(rawEndpoint) == "" {
		return nil, errors.New("missing R2_ENDPOINT or R2_ACCOUNT_ID")
	}
	if accessKey == "" || secretKey == "" {
		return nil, errors.New("missing R2_ACCESS_KEY_ID / R2_SECRET_ACCESS_KEY")
	}
	u, err := url.Parse(rawEndpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("invalid R2 endpoint %q", rawEndpoint)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 32
	transport.MaxIdleConnsPerHost = 16
	return &s3Client{
		bucket:    strings.TrimSpace(bucket),
		region:    cmp.Or(strings.TrimSpace(region), "auto"),
		endpoint:  u,
		accessKey: accessKey,
		secretKey: secretKey,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   30 * time.Minute,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		maxAttempts: 3,
		retryDelay:  time.Second,
	}, nil
}

func parseBatch(r io.Reader) ([]batchOp, error) {
	var ops []batchOp
	sc := bufio.NewScanner(r)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimRight(sc.Text(), "\r\n")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		switch fields[0] {
		case "barrier":
			ops = append(ops, batchOp{kind: "barrier"})
		case "put", "copy":
			if len(fields) < 4 || len(fields) > 5 {
				return nil, fmt.Errorf("line %d: want %s\\t<key>\\t<src>\\t<content-type>[\\t<cache-control>]", lineNo, fields[0])
			}
			op := batchOp{
				kind:        fields[0],
				key:         strings.TrimLeft(strings.TrimSpace(fields[1]), "/"),
				src:         strings.TrimSpace(fields[2]),
				contentType: strings.TrimSpace(fields[3]),
			}
			if len(fields) == 5 {
				op.cacheControl = strings.TrimSpace(fields[4])
			}
			if op.key == "" || op.src == "" || op.contentType == "" {
				return nil, fmt.Errorf("line %d: empty key/src/content-type", lineNo)
			}
			if op.kind == "copy" {
				op.src = strings.TrimLeft(op.src, "/")
			}
			ops = append(ops, op)
		default:
			return nil, fmt.Errorf("line %d: unknown op %q", lineNo, fields[0])
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return ops, nil
}

func (c *s3Client) runBatch(ctx context.Context, ops []batchOp, concurrency int) error {
	var stage []batchOp
	flush := func() error {
		if len(stage) == 0 {
			return nil
		}
		err := c.runStage(ctx, stage, concurrency)
		stage = stage[:0]
		return err
	}
	for _, op := range ops {
		if op.kind == "barrier" {
			if err := flush(); err != nil {
				return err
			}
			continue
		}
		stage = append(stage, op)
	}
	return flush()
}

func (c *s3Client) runStage(ctx context.Context, ops []batchOp, concurrency int) error {
	sem := make(chan struct{}, concurrency)
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	for _, op := range ops {
		wg.Add(1)
		sem <- struct{}{}
		go func(op batchOp) {
			defer wg.Done()
			defer func() { <-sem }()
			var err error
			switch op.kind {
			case "put":
				err = c.putFile(ctx, op.key, op.src, op.contentType, op.cacheControl)
			case "copy":
				err = c.copyObject(ctx, op.key, op.src, op.contentType, op.cacheControl)
			}
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}(op)
	}
	wg.Wait()
	return firstErr
}

func (c *s3Client) bucketURL() string {
	return c.endpoint.Scheme + "://" + c.endpoint.Host + "/" + s3Escape(c.bucket)
}

func (c *s3Client) objectURL(key string) string {
	return c.bucketURL() + "/" + s3Escape(key)
}

func (c *s3Client) headBucket(ctx context.Context) error {
	return c.doRetrying(ctx, "HEAD "+c.bucket, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.bucketURL(), nil)
		if err != nil {
			return nil, err
		}
		c.sign(req, emptyPayloadHash, time.Now())
		return req, nil
	})
}

func (c *s3Client) putFile(ctx context.Context, key, filePath, contentType, cacheControl string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()
	sum := sha256.New()
	size, err := io.Copy(sum, f)
	if err != nil {
		return err
	}
	payloadHash := hex.EncodeToString(sum.Sum(nil))
	if err := c.doRetrying(ctx, "PUT "+key, func() (*http.Request, error) {
		var body io.Reader = http.NoBody
		if size > 0 {
			body = io.NewSectionReader(f, 0, size)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.objectURL(key), body)
		if err != nil {
			return nil, err
		}
		req.ContentLength = size
		req.Header.Set("Content-Type", contentType)
		if cacheControl != "" {
			req.Header.Set("Cache-Control", cacheControl)
		}
		c.sign(req, payloadHash, time.Now())
		return req, nil
	}); err != nil {
		return err
	}
	fmt.Printf("uploaded %s (%d bytes)\n", key, size)
	return nil
}

func (c *s3Client) copyObject(ctx context.Context, dstKey, srcKey, contentType, cacheControl string) error {
	copySource := "/" + s3Escape(c.bucket) + "/" + s3Escape(srcKey)
	if err := c.doRetrying(ctx, "COPY "+srcKey+" -> "+dstKey, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.objectURL(dstKey), http.NoBody)
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-Amz-Copy-Source", copySource)
		req.Header.Set("X-Amz-Metadata-Directive", "REPLACE")
		req.Header.Set("Content-Type", contentType)
		if cacheControl != "" {
			req.Header.Set("Cache-Control", cacheControl)
		}
		c.sign(req, emptyPayloadHash, time.Now())
		return req, nil
	}); err != nil {
		return err
	}
	fmt.Printf("copied %s -> %s\n", srcKey, dstKey)
	return nil
}

func (c *s3Client) doRetrying(ctx context.Context, label string, makeReq func() (*http.Request, error)) error {
	attempts := max(1, c.maxAttempts)
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		req, err := makeReq()
		if err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		resp, err := c.httpClient.Do(req)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			if resp.StatusCode/100 == 2 {
				return nil
			}
			msg := s3ErrorMessage(resp.Status, body)
			lastErr = fmt.Errorf("%s: %s", label, msg)
			if resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
				return lastErr
			}
		} else {
			lastErr = fmt.Errorf("%s: %w", label, err)
		}
		if attempt < attempts {
			delay := c.retryDelay * time.Duration(1<<(attempt-1))
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}
	}
	return lastErr
}

func s3ErrorMessage(status string, body []byte) string {
	var e struct{ Code, Message string }
	if xml.Unmarshal(body, &e) == nil && e.Code != "" {
		return status + ": " + e.Code + ": " + e.Message
	}
	return status
}

func (c *s3Client) sign(req *http.Request, payloadHash string, t time.Time) {
	t = t.UTC()
	date, amzDate := t.Format("20060102"), t.Format("20060102T150405Z")
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	headers := map[string]string{"host": cmp.Or(req.Host, req.URL.Host)}
	for name, values := range req.Header {
		trimmed := make([]string, len(values))
		for i, v := range values {
			trimmed[i] = strings.Join(strings.Fields(v), " ")
		}
		headers[strings.ToLower(name)] = strings.Join(trimmed, ",")
	}
	names := slices.Sorted(maps.Keys(headers))
	var canonical strings.Builder
	for _, name := range names {
		canonical.WriteString(name + ":" + headers[name] + "\n")
	}
	signed := strings.Join(names, ";")
	canonicalReq := req.Method + "\n" + req.URL.EscapedPath() + "\n\n" + canonical.String() + "\n" + signed + "\n" + payloadHash
	scope := date + "/" + c.region + "/s3/aws4_request"
	hash := sha256.Sum256([]byte(canonicalReq))
	key := hmacSHA256([]byte("AWS4"+c.secretKey), date)
	for _, s := range []string{c.region, "s3", "aws4_request"} {
		key = hmacSHA256(key, s)
	}
	signature := hmacSHA256(key, "AWS4-HMAC-SHA256\n"+amzDate+"\n"+scope+"\n"+hex.EncodeToString(hash[:]))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+c.accessKey+"/"+scope+
		", SignedHeaders="+signed+", Signature="+hex.EncodeToString(signature))
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func s3Escape(s string) string {
	var b strings.Builder
	for i := range len(s) {
		if ch := s[i]; 'A' <= ch && ch <= 'Z' || 'a' <= ch && ch <= 'z' || '0' <= ch && ch <= '9' || strings.IndexByte("-._~/", ch) >= 0 {
			b.WriteByte(ch)
		} else {
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}
