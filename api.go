package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxBytes = 20 * 1024 * 1024

type Gateway struct {
	cfg                       Config
	store                     *Store
	client                    *http.Client
	tgBase, maxBase, fileBase string
}

func (g *Gateway) request(ctx context.Context, method, endpoint, token, contentType string, body io.Reader) ([]byte, error) {
	req, e := http.NewRequestWithContext(ctx, method, endpoint, body)
	if e != nil {
		return nil, fmt.Errorf("некорректный адрес запроса")
	}
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, e := g.client.Do(req)
	if e != nil {
		return nil, fmt.Errorf("ошибка соединения (%T)", e)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if len(b) > maxBytes {
		return nil, fmt.Errorf("превышен размер 20 МБ")
	}
	return b, e
}
func (g *Gateway) json(ctx context.Context, method, endpoint, token string, payload, out any) error {
	var body io.Reader
	if payload != nil {
		b, e := json.Marshal(payload)
		if e != nil {
			return e
		}
		body = bytes.NewReader(b)
	}
	b, e := g.request(ctx, method, endpoint, token, "application/json", body)
	if e != nil {
		return e
	}
	if e = json.Unmarshal(b, out); e != nil {
		return fmt.Errorf("некорректный JSON ответа")
	}
	return nil
}
func (g *Gateway) tg(ctx context.Context, method string, payload any, result any) error {
	var envelope struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if e := g.json(ctx, "POST", g.tgBase+"/bot"+g.cfg.Telegram.Token+"/"+method, "", payload, &envelope); e != nil {
		return e
	}
	if !envelope.OK {
		return fmt.Errorf("Telegram отклонил запрос")
	}
	if result != nil {
		return json.Unmarshal(envelope.Result, result)
	}
	return nil
}

type maxMessage struct {
	Sender struct {
		UserID int64 `json:"user_id"`
	} `json:"sender"`
	Body struct {
		Mid  string `json:"mid"`
		Text string `json:"text"`
	} `json:"body"`
	Link *struct {
		Type    string      `json:"type"`
		Mid     string      `json:"mid"`
		Message *maxMessage `json:"message"`
	} `json:"link"`
}

func (g *Gateway) sendMAX(ctx context.Context, target url.Values, text string, attachments []any) (string, error) {
	payload := map[string]any{"text": text}
	if len(attachments) > 0 {
		payload["attachments"] = attachments
	}
	var out struct {
		Message maxMessage `json:"message"`
		Body    struct {
			Mid string `json:"mid"`
		} `json:"body"`
		Mid string `json:"mid"`
	}
	if e := g.json(ctx, "POST", g.maxBase+"/messages?"+target.Encode(), g.cfg.Max.Token, payload, &out); e != nil {
		return "", e
	}
	mid := out.Message.Body.Mid
	if mid == "" {
		mid = out.Body.Mid
	}
	if mid == "" {
		mid = out.Mid
	}
	if mid == "" {
		return "", fmt.Errorf("MAX не вернул mid")
	}
	return mid, nil
}
func (g *Gateway) upload(ctx context.Context, kind, name, ct string, data []byte) (any, error) {
	var info struct {
		URL string `json:"url"`
	}
	if e := g.json(ctx, "POST", g.maxBase+"/uploads?type="+url.QueryEscape(kind), g.cfg.Max.Token, nil, &info); e != nil {
		return nil, e
	}
	u, e := url.Parse(info.URL)
	if e != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("небезопасный URL загрузки")
	}
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	h := makeHeader(name, ct)
	part, e := w.CreatePart(h)
	if e != nil {
		return nil, e
	}
	if _, e = part.Write(data); e != nil {
		return nil, e
	}
	if e = w.Close(); e != nil {
		return nil, e
	}
	raw, e := g.request(ctx, "POST", info.URL, "", w.FormDataContentType(), &b)
	if e != nil {
		return nil, e
	}
	var out struct {
		Token  string `json:"token"`
		Photos map[string]struct {
			Token string `json:"token"`
		} `json:"photos"`
	}
	if e = json.Unmarshal(raw, &out); e != nil {
		return nil, e
	}
	if out.Token == "" {
		for _, p := range out.Photos {
			if p.Token != "" {
				out.Token = p.Token
				break
			}
		}
	}
	if out.Token == "" {
		return nil, fmt.Errorf("нет токена вложения")
	}
	if !pause(ctx, 3*time.Second) {
		return nil, ctx.Err()
	}
	return map[string]any{"type": kind, "payload": map[string]string{"token": out.Token}}, nil
}
func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
func trimText(s string) string { return strings.TrimSpace(s) }
