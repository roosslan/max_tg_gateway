package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type tgMessage struct {
	ID   int64 `json:"message_id"`
	From struct {
		ID       int64  `json:"id"`
		First    string `json:"first_name"`
		Last     string `json:"last_name"`
		Username string `json:"username"`
	} `json:"from"`
	Chat struct {
		ID    int64  `json:"id"`
		Type  string `json:"type"`
		Title string `json:"title"`
	} `json:"chat"`
	Text    string `json:"text"`
	Caption string `json:"caption"`
	Photos  []struct {
		FileID string `json:"file_id"`
	} `json:"photo"`
}

func (m tgMessage) label() string {
	name := strings.TrimSpace(m.From.First + " " + m.From.Last)
	if name == "" && m.From.Username != "" {
		name = "@" + m.From.Username
	}
	if name == "" && m.From.ID != 0 {
		name = strconv.FormatInt(m.From.ID, 10)
	}
	base := "Telegram"
	switch m.Chat.Type {
	case "private":
		base = "ЛС"
	case "group", "supergroup":
		base = "Группа"
	case "channel":
		base = "Канал"
	}
	if m.Chat.Title != "" {
		base += " «" + m.Chat.Title + "»"
	}
	if name != "" && m.Chat.Type != "channel" {
		base += " | " + name
	}
	return base
}
func (g *Gateway) handleTG(ctx context.Context, raw json.RawMessage) error {
	var u struct {
		Message *tgMessage `json:"message"`
		Channel *tgMessage `json:"channel_post"`
	}
	if e := json.Unmarshal(raw, &u); e != nil {
		return e
	}
	m := u.Message
	if m == nil {
		m = u.Channel
	}
	if m == nil {
		return nil
	}
	target := scalar(g.cfg.Routes[strconv.FormatInt(m.From.ID, 10)])
	if target == "" {
		target = scalar(g.cfg.Routes[strconv.FormatInt(m.Chat.ID, 10)])
	}
	if target == "" {
		return nil
	}
	text := m.Text
	if text == "" {
		text = m.Caption
	}
	if text == "" && len(m.Photos) == 0 {
		return nil
	}
	label := m.label()
	if text != "" {
		text = label + ":\n" + text
	} else {
		text = label
	}
	var attachments []any
	if len(m.Photos) > 0 {
		var file struct {
			Path string `json:"file_path"`
		}
		if e := g.tg(ctx, "getFile", map[string]string{"file_id": m.Photos[len(m.Photos)-1].FileID}, &file); e != nil {
			return e
		}
		if file.Path == "" {
			return fmt.Errorf("Telegram не вернул путь фотографии")
		}
		data, e := g.request(ctx, "GET", g.fileBase+"/file/bot"+g.cfg.Telegram.Token+"/"+file.Path, "", "", nil)
		if e != nil {
			return e
		}
		a, e := g.upload(ctx, "image", "photo.jpg", "image/jpeg", data)
		if e != nil {
			return e
		}
		attachments = append(attachments, a)
	}
	mid, e := g.sendMAX(ctx, url.Values{"chat_id": {target}}, text, attachments)
	if e != nil {
		return e
	}
	return g.store.remember(mid, Entry{ChatID: m.Chat.ID, MessageID: m.ID, Label: label})
}
func (g *Gateway) handleMAX(ctx context.Context, raw json.RawMessage) error {
	var u struct {
		Type    string     `json:"update_type"`
		Message maxMessage `json:"message"`
	}
	if e := json.Unmarshal(raw, &u); e != nil {
		return e
	}
	if u.Type != "message_created" {
		return nil
	}
	m := u.Message
	if scalar(g.cfg.Max.OwnerID) == "" || strconv.FormatInt(m.Sender.UserID, 10) != scalar(g.cfg.Max.OwnerID) {
		return nil
	}
	if m.Link != nil && m.Link.Type == "reply" {
		mid := m.Link.Mid
		if mid == "" && m.Link.Message != nil {
			mid = m.Link.Message.Body.Mid
		}
		if entry, ok := g.store.snapshot().Entries[mid]; ok {
			if trimText(m.Body.Text) == "" {
				return nil
			}
			return g.tg(ctx, "sendMessage", map[string]any{"chat_id": entry.ChatID, "text": m.Body.Text, "reply_parameters": map[string]any{"message_id": entry.MessageID, "allow_sending_without_reply": true}}, nil)
		}
	}
	link := firstURL(m.Body.Text)
	if link == "" {
		return nil
	}
	return g.handleLink(ctx, strconv.FormatInt(m.Sender.UserID, 10), link)
}

// Полученная пачка сохраняется до доставки. Курсор подтверждается вместе с очередью.
func (g *Gateway) poll(ctx context.Context, source string) error {
	for ctx.Err() == nil {
		s := g.store.snapshot()
		pending := s.PendingTG
		if source == "max" {
			pending = s.PendingMAX
		}
		if len(pending) > 0 {
			var e error
			if source == "tg" {
				e = g.handleTG(ctx, pending[0])
			} else {
				e = g.handleMAX(ctx, pending[0])
			}
			if e != nil {
				log.Printf("Доставка %s не выполнена: %v", source, e)
				if !pause(ctx, 5*time.Second) {
					return ctx.Err()
				}
				continue
			}
			if e = g.store.change(func(v *State) {
				if source == "tg" {
					v.PendingTG = v.PendingTG[1:]
				} else {
					v.PendingMAX = v.PendingMAX[1:]
				}
			}); e != nil {
				return e
			}
			continue
		}
		if source == "tg" {
			var updates []json.RawMessage
			e := g.tg(ctx, "getUpdates", map[string]any{"offset": s.Offset, "timeout": 30, "allowed_updates": []string{"message", "channel_post"}}, &updates)
			if e != nil {
				log.Printf("Опрос Telegram: %v", e)
				if !pause(ctx, 5*time.Second) {
					return ctx.Err()
				}
				continue
			}
			next := s.Offset
			for _, r := range updates {
				var u struct {
					ID int64 `json:"update_id"`
				}
				if e = json.Unmarshal(r, &u); e != nil {
					return e
				}
				if u.ID >= next {
					next = u.ID + 1
				}
			}
			if len(updates) > 0 {
				if e = g.store.change(func(v *State) { v.PendingTG = updates; v.Offset = next }); e != nil {
					return e
				}
			}
		} else {
			q := url.Values{"timeout": {"30"}, "limit": {"100"}}
			if len(s.Marker) > 0 && string(s.Marker) != "null" {
				q.Set("marker", strings.Trim(string(s.Marker), "\""))
			}
			var out struct {
				Updates []json.RawMessage `json:"updates"`
				Marker  json.RawMessage   `json:"marker"`
			}
			e := g.json(ctx, "GET", g.maxBase+"/updates?"+q.Encode(), g.cfg.Max.Token, nil, &out)
			if e != nil {
				log.Printf("Опрос MAX: %v", e)
				if !pause(ctx, 5*time.Second) {
					return ctx.Err()
				}
				continue
			}
			if e = g.store.change(func(v *State) {
				v.PendingMAX = out.Updates
				if len(out.Marker) > 0 {
					v.Marker = out.Marker
				}
			}); e != nil {
				return e
			}
		}
	}
	return ctx.Err()
}
