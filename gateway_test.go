package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, e := openStore(filepath.Join(t.TempDir(), "state.json"))
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func TestКонфигурация(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ini.toml")
	for _, on := range []string{`"yes"`, `true`, `1`} {
		raw := "[max]\ntoken='max'\nowner_id='405492831'\n[telegram]\non=" + on + "\ntoken='tg'\n[tg_to_max]\n'123'='-456'\n"
		if e := os.WriteFile(path, []byte(raw), 0600); e != nil {
			t.Fatal(e)
		}
		c, e := loadConfig(path)
		if e != nil || !c.enabled() {
			t.Fatalf("конфигурация: %v", e)
		}
	}
	_ = os.WriteFile(path, []byte("[max]\ntoken=''"), 0600)
	if _, e := loadConfig(path); e == nil {
		t.Fatal("пустой токен принят")
	}
}
func TestСовместимостьСостояния(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	_ = os.WriteFile(path, []byte(`{"version":1,"entries":{"mid-1":{"tg_chat_id":-100999,"tg_message_id":7,"label":"ЛС | Иван","ts":1}}}`), 0600)
	s, e := openStore(path)
	if e != nil {
		t.Fatal(e)
	}
	if s.snapshot().Entries["mid-1"].ChatID != -100999 {
		t.Fatal("потеря привязки")
	}
	if e = s.change(func(v *State) { v.PendingTG = []json.RawMessage{json.RawMessage(`{"update_id":9}`)}; v.Offset = 10 }); e != nil {
		t.Fatal(e)
	}
	s, e = openStore(path)
	if e != nil {
		t.Fatal(e)
	}
	if s.snapshot().Offset != 10 || len(s.snapshot().PendingTG) != 1 {
		t.Fatal("очередь потеряна")
	}
}
func TestОшибкаЗаписиНеМеняетПамять(t *testing.T) {
	s := newStore(t)
	s.path = filepath.Join(t.TempDir(), "directory")
	_ = os.Mkdir(s.path, 0700)
	if e := s.remember("new", Entry{ChatID: 42}); e == nil {
		t.Fatal("ошибка не возвращена")
	}
	if len(s.snapshot().Entries) != 0 {
		t.Fatal("память изменилась")
	}
}
func TestПовреждённоеСостояние(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	_ = os.WriteFile(path, []byte("{"), 0600)
	if _, e := openStore(path); e == nil {
		t.Fatal("повреждённое состояние принято")
	}
}
func TestОтветТолькоВладельца(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["chat_id"] != float64(123) {
			t.Error("неверный адресат")
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	defer server.Close()
	s := newStore(t)
	if e := s.remember("known", Entry{ChatID: 123, MessageID: 7}); e != nil {
		t.Fatal(e)
	}
	g := Gateway{store: s, client: server.Client(), tgBase: server.URL}
	g.cfg.Max.OwnerID = "405492831"
	for _, id := range []string{"999", "405492831"} {
		raw := json.RawMessage(`{"update_type":"message_created","message":{"sender":{"user_id":` + id + `},"body":{"text":"ответ"},"link":{"type":"reply","message":{"body":{"mid":"known"}}}}}`)
		if e := g.handleMAX(context.Background(), raw); e != nil {
			t.Fatal(e)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("нарушен контроль доступа")
	}
}
func TestОшибкаTelegramВозвращается(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"ok":false}`)) }))
	defer server.Close()
	g := Gateway{client: server.Client(), tgBase: server.URL}
	if e := g.tg(context.Background(), "sendMessage", nil, nil); e == nil {
		t.Fatal("ошибка скрыта")
	}
}
func TestTLSОтклоняетНедоверенныйСертификат(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	g := Gateway{client: &http.Client{Timeout: time.Second}}
	if _, e := g.request(context.Background(), "GET", server.URL, "", "", nil); e == nil {
		t.Fatal("сертификат принят")
	}
}
func TestМаршрутизацияЧата(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("chat_id") != "-456" {
			t.Error("неверный чат")
		}
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"sent"}}}`))
	}))
	defer server.Close()
	g := Gateway{client: server.Client(), maxBase: server.URL, store: newStore(t)}
	g.cfg.Routes = map[string]any{"-123": "-456"}
	if e := g.handleTG(context.Background(), json.RawMessage(`{"channel_post":{"message_id":8,"chat":{"id":-123,"type":"channel","title":"Новости"},"text":"текст"}}`)); e != nil {
		t.Fatal(e)
	}
	if g.store.snapshot().Entries["sent"].MessageID != 8 {
		t.Fatal("привязка не сохранена")
	}
}
func TestОчередьПереживаетСбойДоставки(t *testing.T) {
	s := newStore(t)
	raw := json.RawMessage(`{"message":{"message_id":8,"from":{"id":123},"chat":{"id":123,"type":"private"},"text":"текст"}}`)
	if e := s.change(func(v *State) { v.PendingTG = []json.RawMessage{raw}; v.Offset = 10 }); e != nil {
		t.Fatal(e)
	}
	var failed atomic.Bool
	failed.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failed.Load() {
			w.WriteHeader(503)
			cancel()
			return
		}
		_, _ = w.Write([]byte(`{"message":{"body":{"mid":"sent"}}}`))
	}))
	defer server.Close()
	g := Gateway{store: s, client: server.Client(), maxBase: server.URL}
	g.cfg.Routes = map[string]any{"123": "-456"}
	if e := g.poll(ctx, "tg"); !errors.Is(e, context.Canceled) {
		t.Fatalf("ошибка остановки: %v", e)
	}
	restarted, e := openStore(s.path)
	if e != nil {
		t.Fatal(e)
	}
	if len(restarted.snapshot().PendingTG) != 1 {
		t.Fatal("недоставленное сообщение потеряно")
	}
	failed.Store(false)
	g.store = restarted
	if e = g.handleTG(context.Background(), restarted.snapshot().PendingTG[0]); e != nil {
		t.Fatal(e)
	}
	if restarted.snapshot().Entries["sent"].ChatID != 123 {
		t.Fatal("повторная доставка не выполнена")
	}
}
func TestЛокальныеСсылкиЗапрещены(t *testing.T) {
	_, _, _, _, e := fetchURL(context.Background(), "http://127.0.0.1/test")
	if e == nil {
		t.Fatal("локальная ссылка разрешена")
	}
}
func TestИзвлечениеСсылки(t *testing.T) {
	if got := firstURL("Текст https://example.org/page."); got != "https://example.org/page" {
		t.Fatal(got)
	}
}
func TestОшибкиНеРаскрываютТокен(t *testing.T) {
	g := Gateway{client: &http.Client{Timeout: time.Millisecond}}
	_, e := g.request(context.Background(), "GET", "http://127.0.0.1:1/botSECRET/test", "", "", nil)
	if e == nil || strings.Contains(e.Error(), "SECRET") {
		t.Fatal("небезопасная ошибка")
	}
}

func TestПодтверждённоеОбновлениеНеОтправляетсяПовторно(t *testing.T) {
	s := newStore(t)
	if e := s.change(func(v *State) {
		v.PendingTG = []json.RawMessage{json.RawMessage(`{"update_id":9,"message":{"message_id":8,"from":{"id":123},"chat":{"id":123,"type":"private"},"text":"текст"}}`)}
		v.Offset = 10
	}); e != nil {
		t.Fatal(e)
	}
	var sent atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/messages" {
			sent.Add(1)
			_, _ = w.Write([]byte(`{"message":{"body":{"mid":"sent"}}}`))
			return
		}
		var body struct {
			Offset int64 `json:"offset"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Offset != 10 {
			t.Error("курсор не восстановлен")
		}
		cancel()
		_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
	}))
	defer server.Close()
	g := Gateway{store: s, client: server.Client(), maxBase: server.URL, tgBase: server.URL}
	g.cfg.Routes = map[string]any{"123": "-456"}
	_ = g.poll(ctx, "tg")
	restored, e := openStore(s.path)
	if e != nil {
		t.Fatal(e)
	}
	if len(restored.snapshot().PendingTG) != 0 || sent.Load() != 1 {
		t.Fatal("подтверждение доставки не сохранено")
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	g.store = restored
	_ = g.poll(ctx2, "tg")
	if sent.Load() != 1 {
		t.Fatal("повторная отправка подтверждённого обновления")
	}
}
func TestФотографияНеТеряетсяПриОшибкеСкачивания(t *testing.T) {
	var sent atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/messages" {
			sent.Add(1)
		}
		_, _ = w.Write([]byte(`{"ok":false}`))
	}))
	defer server.Close()
	g := Gateway{store: newStore(t), client: server.Client(), tgBase: server.URL, maxBase: server.URL}
	g.cfg.Routes = map[string]any{"123": "-456"}
	e := g.handleTG(context.Background(), json.RawMessage(`{"message":{"message_id":1,"from":{"id":123},"chat":{"id":123},"caption":"подпись","photo":[{"file_id":"photo"}]}}`))
	if e == nil || sent.Load() != 0 {
		t.Fatal("подпись отправлена без фотографии")
	}
}
func TestОграничениеРазмераОтвета(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(strings.Repeat("x", maxBytes+1))) }))
	defer server.Close()
	g := Gateway{client: server.Client()}
	if _, e := g.request(context.Background(), "GET", server.URL, "", "", nil); e == nil {
		t.Fatal("слишком большой ответ принят")
	}
}

func TestЧтениеСтраницыИФайла(t *testing.T) {
	article := strings.Repeat("Это содержательный абзац русской статьи с описанием работы шлюза и доставки сообщений между мессенджерами. ", 30)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/article":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><head><title>Статья</title></head><body><nav>Меню</nav><article><h1>Статья</h1><p>" + article + "</p></article></body></html>"))
		case "/document":
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write([]byte("%PDF-1.7"))
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	text, _, _, data, e := fetchWithClient(context.Background(), server.URL+"/article", server.Client())
	if e != nil || data != nil || !strings.Contains(text, "доставки сообщений") {
		t.Fatalf("текст статьи не извлечён: %v", e)
	}
	_, name, ct, data, e := fetchWithClient(context.Background(), server.URL+"/document", server.Client())
	if e != nil || name != "document.pdf" || ct != "application/pdf" || string(data) != "%PDF-1.7" {
		t.Fatalf("файл не получен: %s %s %v", name, ct, e)
	}
	if _, _, _, _, e = fetchWithClient(context.Background(), server.URL+"/missing", server.Client()); e == nil {
		t.Fatal("ошибка загрузки скрыта")
	}
}
