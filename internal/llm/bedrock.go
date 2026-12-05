package llm

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// BedrockConfig configures the AWS Bedrock Converse-Stream adapter using SigV4.
type BedrockConfig struct {
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	EndpointURL     string // optional custom endpoint (for VPC endpoints or tests)
	HTTPClient      *http.Client
	MaxRetries      int
	BaseBackoff     time.Duration
	Clock           func() time.Time
}

// BedrockProvider implements Provider against AWS Bedrock Runtime ConverseStream.
type BedrockProvider struct {
	region          string
	accessKeyID     string
	secretAccessKey string
	sessionToken    string
	endpointURL     string
	httpClient      *http.Client
	maxRetries      int
	baseBackoff     time.Duration
	clock           func() time.Time
}

// NewBedrockProvider constructs a configured AWS Bedrock Runtime provider.
func NewBedrockProvider(cfg BedrockConfig) (*BedrockProvider, error) {
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = "us-east-1"
	}
	if strings.TrimSpace(cfg.AccessKeyID) == "" || strings.TrimSpace(cfg.SecretAccessKey) == "" {
		return nil, errors.New("llm: bedrock AWS AccessKeyID and SecretAccessKey are required")
	}
	ep := strings.TrimRight(cfg.EndpointURL, "/")
	if ep == "" {
		ep = fmt.Sprintf("https://bedrock-runtime.%s.amazonaws.com", region)
	}
	client := cfg.HTTPClient
	if client == nil {
		client = NewPooledHTTPClient()
	}
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	maxRetries, baseBackoff := normalizeRetrySettings(cfg.MaxRetries, cfg.BaseBackoff)

	return &BedrockProvider{
		region:          region,
		accessKeyID:     strings.TrimSpace(cfg.AccessKeyID),
		secretAccessKey: strings.TrimSpace(cfg.SecretAccessKey),
		sessionToken:    strings.TrimSpace(cfg.SessionToken),
		endpointURL:     ep,
		httpClient:      client,
		maxRetries:      maxRetries,
		baseBackoff:     baseBackoff,
		clock:           clock,
	}, nil
}

// StreamChat sends a Bedrock ConverseStream request signed with AWS SigV4.
func (p *BedrockProvider) StreamChat(ctx context.Context, req ChatRequest) (<-chan StreamChunk, error) {
	model := strings.TrimSpace(req.Model)
	if model == "" {
		return nil, errors.New("llm: bedrock model ID is required")
	}

	payload, err := p.buildPayload(req)
	if err != nil {
		return nil, err
	}

	endpoint := fmt.Sprintf("%s/model/%s/converse-stream", p.endpointURL, url.PathEscape(model))
	resp, err := doJSONStreamWithRetry(ctx, p.httpClient, "bedrock", endpoint, payload, p.maxRetries, p.baseBackoff, func(httpReq *http.Request, body []byte) error {
		httpReq.Header.Set("Accept", "application/vnd.amazon.eventstream")
		return p.signSigV4(httpReq, body)
	})
	if err != nil {
		return nil, err
	}

	out := make(chan StreamChunk, 32)
	go p.consumeEventStream(ctx, resp.Body, out)
	return out, nil
}

func (p *BedrockProvider) buildPayload(req ChatRequest) ([]byte, error) {
	var sys []map[string]string
	if s := strings.TrimSpace(req.SystemPrompt); s != "" {
		sys = append(sys, map[string]string{"text": s})
	}
	if a := strings.TrimSpace(req.AgentsMD); a != "" {
		sys = append(sys, map[string]string{"text": a})
	}

	var msgs []map[string]any
	for _, m := range req.Messages {
		var content []map[string]any
		for _, blk := range m.Content {
			switch blk.Type {
			case "text":
				if blk.Text != "" {
					content = append(content, map[string]any{"text": blk.Text})
				}
			case "tool_use":
				var inputAny any = map[string]any{}
				if len(blk.Input) > 0 {
					_ = json.Unmarshal(blk.Input, &inputAny)
				}
				content = append(content, map[string]any{
					"toolUse": map[string]any{
						"toolUseId": blk.ID,
						"name":      blk.Name,
						"input":     inputAny,
					},
				})
			case "tool_result":
				status := "success"
				if blk.IsError {
					status = "error"
				}
				content = append(content, map[string]any{
					"toolResult": map[string]any{
						"toolUseId": blk.ToolUseID,
						"status":    status,
						"content":   []map[string]any{{"text": blk.Content}},
					},
				})
			}
		}
		if len(content) > 0 {
			msgs = append(msgs, map[string]any{
				"role":    string(m.Role),
				"content": content,
			})
		}
	}

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokens
	}

	body := map[string]any{
		"messages": msgs,
		"inferenceConfig": map[string]any{
			"maxTokens": maxTokens,
		},
	}
	if len(sys) > 0 {
		body["system"] = sys
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			var schemaAny any = map[string]any{}
			if len(t.InputSchema) > 0 {
				_ = json.Unmarshal(t.InputSchema, &schemaAny)
			}
			tools = append(tools, map[string]any{
				"toolSpec": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"inputSchema": map[string]any{"json": schemaAny},
				},
			})
		}
		body["toolConfig"] = map[string]any{"tools": tools}
	}

	return json.Marshal(body)
}

// signSigV4 signs req using AWS Signature Version 4 for service "bedrock".
func (p *BedrockProvider) signSigV4(req *http.Request, body []byte) error {
	now := p.clock().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")

	payloadHash := sha256Hex(body)
	req.Header.Set("Host", req.URL.Host)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if p.sessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", p.sessionToken)
	}

	signedHeaders := []string{"content-type", "host", "x-amz-content-sha256", "x-amz-date"}
	if p.sessionToken != "" {
		signedHeaders = append(signedHeaders, "x-amz-security-token")
	}
	sort.Strings(signedHeaders)

	var canonHeaders strings.Builder
	for _, h := range signedHeaders {
		val := req.Header.Get(h)
		if h == "host" && val == "" {
			val = req.URL.Host
		}
		canonHeaders.WriteString(h)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(strings.TrimSpace(val))
		canonHeaders.WriteByte('\n')
	}

	signedHeadersStr := strings.Join(signedHeaders, ";")
	canonURI := req.URL.EscapedPath()
	if canonURI == "" {
		canonURI = "/"
	}
	canonReq := strings.Join([]string{
		req.Method,
		canonURI,
		req.URL.RawQuery,
		canonHeaders.String(),
		signedHeadersStr,
		payloadHash,
	}, "\n")

	scope := fmt.Sprintf("%s/%s/bedrock/aws4_request", dateStamp, p.region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonReq)),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+p.secretAccessKey), dateStamp)
	kRegion := hmacSHA256(kDate, p.region)
	kService := hmacSHA256(kRegion, "bedrock")
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	auth := fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		p.accessKeyID, scope, signedHeadersStr, signature,
	)
	req.Header.Set("Authorization", auth)
	return nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func (p *BedrockProvider) consumeEventStream(ctx context.Context, body io.ReadCloser, out chan<- StreamChunk) {
	defer close(out)
	defer body.Close()

	emit := func(chunk StreamChunk) bool {
		select {
		case <-ctx.Done():
			return false
		case out <- chunk:
			return true
		}
	}

	var (
		inToolUse      bool
		activeToolID   string
		activeToolName string
		activeToolJSON strings.Builder
		stopReason     = "end_turn"
	)

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		headers, payload, err := readEventStreamFrame(body)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			emit(StreamChunk{Type: ChunkError, Err: fmt.Errorf("llm: bedrock eventstream read: %w", err)})
			return
		}

		evType := headers[":event-type"]
		msgType := headers[":message-type"]
		if msgType == "exception" {
			emit(StreamChunk{Type: ChunkError, Err: fmt.Errorf("llm: bedrock exception (%s): %s", headers[":exception-type"], strings.TrimSpace(string(payload)))})
			return
		}

		switch evType {
		case "contentBlockStart":
			var ev struct {
				Start struct {
					ToolUse *struct {
						ToolUseID string `json:"toolUseId"`
						Name      string `json:"name"`
					} `json:"toolUse"`
				} `json:"start"`
			}
			if json.Unmarshal(payload, &ev) == nil && ev.Start.ToolUse != nil {
				inToolUse = true
				activeToolID = ev.Start.ToolUse.ToolUseID
				activeToolName = ev.Start.ToolUse.Name
				activeToolJSON.Reset()
			}
		case "contentBlockDelta":
			var ev struct {
				Delta struct {
					Text    string `json:"text"`
					ToolUse *struct {
						Input string `json:"input"`
					} `json:"toolUse"`
				} `json:"delta"`
			}
			if json.Unmarshal(payload, &ev) == nil {
				if ev.Delta.Text != "" {
					if !emit(StreamChunk{Type: ChunkTextDelta, DeltaText: ev.Delta.Text}) {
						return
					}
				}
				if ev.Delta.ToolUse != nil && inToolUse {
					activeToolJSON.WriteString(ev.Delta.ToolUse.Input)
				}
			}
		case "contentBlockStop":
			if inToolUse {
				raw := strings.TrimSpace(activeToolJSON.String())
				if raw == "" {
					raw = "{}"
				}
				tc := &ToolCall{
					ID:        activeToolID,
					Name:      activeToolName,
					InputJSON: json.RawMessage(raw),
				}
				inToolUse = false
				activeToolID = ""
				activeToolName = ""
				activeToolJSON.Reset()
				if !emit(StreamChunk{Type: ChunkToolUse, ToolCall: tc}) {
					return
				}
			}
		case "messageStop":
			var ev struct {
				StopReason string `json:"stopReason"`
			}
			if json.Unmarshal(payload, &ev) == nil && ev.StopReason != "" {
				stopReason = ev.StopReason
			}
		case "metadata":
			var ev struct {
				Usage struct {
					InputTokens  int `json:"inputTokens"`
					OutputTokens int `json:"outputTokens"`
				} `json:"usage"`
			}
			if json.Unmarshal(payload, &ev) == nil {
				u := TokenUsage{
					InputTokens:  ev.Usage.InputTokens,
					OutputTokens: ev.Usage.OutputTokens,
				}
				if !emit(StreamChunk{Type: ChunkUsage, Usage: &u}) {
					return
				}
			}
		}
	}

	emit(StreamChunk{Type: ChunkStop, StopReason: stopReason})
}

// EncodeEventStreamFrame encodes a single AWS binary eventstream message (used by tests & stream framing).
func EncodeEventStreamFrame(headers map[string]string, payload []byte) []byte {
	var hdrBuf []byte
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := headers[k]
		hdrBuf = append(hdrBuf, byte(len(k)))
		hdrBuf = append(hdrBuf, []byte(k)...)
		hdrBuf = append(hdrBuf, 7) // type 7: UTF-8 string
		var lb [2]byte
		binary.BigEndian.PutUint16(lb[:], uint16(len(v)))
		hdrBuf = append(hdrBuf, lb[:]...)
		hdrBuf = append(hdrBuf, []byte(v)...)
	}

	totalLen := uint32(12 + len(hdrBuf) + len(payload) + 4)
	msg := make([]byte, totalLen)
	binary.BigEndian.PutUint32(msg[0:4], totalLen)
	binary.BigEndian.PutUint32(msg[4:8], uint32(len(hdrBuf)))
	preludeCRC := crc32.ChecksumIEEE(msg[0:8])
	binary.BigEndian.PutUint32(msg[8:12], preludeCRC)
	copy(msg[12:12+len(hdrBuf)], hdrBuf)
	copy(msg[12+len(hdrBuf):12+len(hdrBuf)+len(payload)], payload)
	msgCRC := crc32.ChecksumIEEE(msg[0 : totalLen-4])
	binary.BigEndian.PutUint32(msg[totalLen-4:], msgCRC)
	return msg
}

func readEventStreamFrame(r io.Reader) (map[string]string, []byte, error) {
	var prelude [12]byte
	if _, err := io.ReadFull(r, prelude[:]); err != nil {
		return nil, nil, err
	}
	totalLen := binary.BigEndian.Uint32(prelude[0:4])
	headersLen := binary.BigEndian.Uint32(prelude[4:8])
	preludeCRC := binary.BigEndian.Uint32(prelude[8:12])
	if crc32.ChecksumIEEE(prelude[0:8]) != preludeCRC {
		return nil, nil, errors.New("corrupt eventstream prelude CRC")
	}
	if totalLen < 16 || headersLen > totalLen-16 {
		return nil, nil, fmt.Errorf("invalid eventstream frame lengths (%d, %d)", totalLen, headersLen)
	}

	rest := make([]byte, totalLen-12)
	if _, err := io.ReadFull(r, rest); err != nil {
		return nil, nil, err
	}
	bodyCRC := binary.BigEndian.Uint32(rest[len(rest)-4:])
	check := crc32.NewIEEE()
	_, _ = check.Write(prelude[:])
	_, _ = check.Write(rest[:len(rest)-4])
	if check.Sum32() != bodyCRC {
		return nil, nil, errors.New("corrupt eventstream message CRC")
	}

	hdrBytes := rest[:headersLen]
	payload := rest[headersLen : len(rest)-4]
	headers := make(map[string]string)

	for off := 0; off < len(hdrBytes); {
		nameLen := int(hdrBytes[off])
		off++
		if off+nameLen+1 > len(hdrBytes) {
			break
		}
		name := string(hdrBytes[off : off+nameLen])
		off += nameLen
		valType := hdrBytes[off]
		off++
		if valType == 7 { // string
			if off+2 > len(hdrBytes) {
				break
			}
			valLen := int(binary.BigEndian.Uint16(hdrBytes[off : off+2]))
			off += 2
			if off+valLen > len(hdrBytes) {
				break
			}
			headers[name] = string(hdrBytes[off : off+valLen])
			off += valLen
		} else {
			break
		}
	}

	return headers, payload, nil
}
