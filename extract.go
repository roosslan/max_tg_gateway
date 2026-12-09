package main

import (
	"bytes"
	"context"
	"fmt"
	readability "github.com/go-shiori/go-readability"
	"golang.org/x/net/html/charset"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

var urlPattern = regexp.MustCompile(`https?://[^\s<>()]+`)

func firstURL(s string) string { return strings.TrimRight(urlPattern.FindString(s), ".,;!?") }

// Проверка выполняется для каждого соединения, включая переходы по редиректам.
func publicTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, e := net.SplitHostPort(address)
		if e != nil {
			return nil, e
		}
		ips, e := net.DefaultResolver.LookupIPAddr(ctx, host)
		if e != nil {
			return nil, e
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("адрес не найден")
		}
		for _, a := range ips {
			ip := a.IP
			if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
				return nil, fmt.Errorf("доступ к локальным адресам запрещён")
			}
		}
		var last error
		for _, a := range ips {
			c, e := (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, network, net.JoinHostPort(a.IP.String(), port))
			if e == nil {
				return c, nil
			}
			last = e
		}
		return nil, last
	}
	return t
}
func (g *Gateway) handleLink(ctx context.Context, owner, link string) error {
	target := url.Values{"user_id": {owner}}
	text, name, ct, data, e := fetchURL(ctx, link)
	if e != nil {
		_, sendErr := g.sendMAX(ctx, target, "Не удалось обработать ссылку.", nil)
		return sendErr
	}
	if data == nil && len([]rune(text)) <= 3500 {
		_, e = g.sendMAX(ctx, target, text, nil)
		return e
	}
	if data == nil {
		data = []byte(text)
		name = "page.md"
		ct = "text/markdown"
	}
	a, e := g.upload(ctx, "file", name, ct, data)
	if e != nil {
		return e
	}
	_, e = g.sendMAX(ctx, target, name, []any{a})
	return e
}
func fetchURL(ctx context.Context, link string) (text, name, ct string, data []byte, err error) {
	u, e := url.Parse(link)
	if e != nil || (u.Scheme != "https" && u.Scheme != "http") {
		err = fmt.Errorf("некорректная ссылка")
		return
	}
	client := &http.Client{Timeout: 45 * time.Second, Transport: publicTransport(), CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("слишком много перенаправлений")
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return fmt.Errorf("некорректная схема")
		}
		return nil
	}}
	defer client.CloseIdleConnections()
	return fetchWithClient(ctx, link, client)
}

func fetchWithClient(ctx context.Context, link string, client *http.Client) (text, name, ct string, data []byte, err error) {
	req, e := http.NewRequestWithContext(ctx, "GET", link, nil)
	if e != nil {
		err = e
		return
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, e := client.Do(req)
	if e != nil {
		err = fmt.Errorf("ошибка загрузки")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		err = fmt.Errorf("HTTP %d", resp.StatusCode)
		return
	}
	body, e := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if e != nil {
		err = e
		return
	}
	if len(body) > maxBytes {
		err = fmt.Errorf("размер превышает 20 МБ")
		return
	}
	ct, _, _ = mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if ct == "" {
		ct = http.DetectContentType(body)
	}
	if ct == "text/html" || ct == "application/xhtml+xml" {
		reader, decodeErr := charset.NewReader(bytes.NewReader(body), resp.Header.Get("Content-Type"))
		if decodeErr != nil {
			err = decodeErr
			return
		}
		article, e := readability.FromReader(reader, resp.Request.URL)
		if e != nil {
			err = e
			return
		}
		text = strings.TrimSpace(article.TextContent)
		if text == "" {
			err = fmt.Errorf("текст не найден")
			return
		}
		if article.Title != "" {
			text = article.Title + "\n\n" + text
		}
		return
	}
	name = path.Base(resp.Request.URL.Path)
	if name == "." || name == "/" || name == "" {
		name = "file"
	}
	if path.Ext(name) == "" {
		exts, _ := mime.ExtensionsByType(ct)
		if len(exts) > 0 {
			name += exts[0]
		}
	}
	data = body
	return
}
