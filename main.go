package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
)

type ID string

func (i *ID) UnmarshalJSON(b []byte) error {
	var s string
	if len(b) > 0 && b[0] == '"' {
		if e := json.Unmarshal(b, &s); e != nil {
			return e
		}
	} else {
		s = string(b)
	}
	if _, e := strconv.ParseInt(s, 10, 64); e != nil {
		return e
	}
	*i = ID(s)
	return nil
}

type User struct {
	ID    ID
	First string `json:"first_name"`
	Last  string `json:"last_name"`
}
type Chat struct {
	ID   ID
	Type string
}
type Message struct {
	Chat Chat
	From User
	Text string
}
type Callback struct {
	ID      string
	From    User
	Message Message
	Data    string
}
type Update struct {
	ID       int64 `json:"update_id"`
	Message  *Message
	Callback *Callback `json:"callback_query"`
}
type Request struct {
	Action, Group, User, Name, Kind, Event string
	Number, Cycle, ID                      int
}
type Option struct {
	Number, Start, End int
	Label              string
}
type Entry struct {
	ID, Cycle, Number, Start, End int
	Name, Kind, Status, Label     string
}
type Response struct {
	Message string
	Cycle   int
	Options []Option
	Entries []Entry
}
type Outbox struct {
	ID             int
	Group, Message string
}
type Button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}
type Bot struct {
	base, api, key string
	client         *http.Client
}

var labels = map[string]string{"juz": "جزء", "hizb": "حزب", "page": "صفحه"}

func env(k, d string) string {
	if x := os.Getenv(k); x != "" {
		return x
	}
	return d
}
func (b *Bot) call(ctx context.Context, method string, body any, result any) error {
	raw, e := json.Marshal(body)
	if e != nil {
		return e
	}
	r, e := http.NewRequestWithContext(ctx, "POST", b.base+"/"+method, bytes.NewReader(raw))
	if e != nil {
		return errors.New("invalid Bale request")
	}
	r.Header.Set("Content-Type", "application/json")
	res, e := b.client.Do(r)
	if e != nil {
		return errors.New("Bale connection failed")
	}
	defer res.Body.Close()
	var v struct {
		OK          bool
		Result      json.RawMessage
		Description string
	}
	if res.StatusCode != 200 {
		return fmt.Errorf("Bale %s HTTP %d", method, res.StatusCode)
	}
	if e = json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&v); e != nil {
		return e
	}
	if !v.OK {
		return fmt.Errorf("Bale %s rejected request", method)
	}
	if result != nil {
		return json.Unmarshal(v.Result, result)
	}
	return nil
}
func (b *Bot) backend(ctx context.Context, method, path string, body, result any) error {
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	r, e := http.NewRequestWithContext(ctx, method, b.api+path, bytes.NewReader(raw))
	if e != nil {
		return e
	}
	r.Header.Set("Authorization", "Bearer "+b.key)
	r.Header.Set("Content-Type", "application/json")
	res, e := b.client.Do(r)
	if e != nil {
		return errors.New("backend connection failed")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("backend HTTP %d", res.StatusCode)
	}
	if result != nil {
		return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(result)
	}
	return nil
}
func menu() [][]Button {
	return [][]Button{{{"جزءخوانی", "list:juz:0"}, {"حزب‌خوانی", "list:hizb:0"}}, {{"صفحه‌خوانی", "list:page:0"}, {"رزروهای من", "mine"}}, {{"گزارش ختم", "status"}}}
}
func chunks(s string) []string {
	var out []string
	for utf8.RuneCountInString(s) > 3000 {
		n := 0
		for i := range s {
			if n == 3000 {
				out = append(out, s[:i])
				s = s[i:]
				break
			}
			n++
		}
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}
func (b *Bot) send(ctx context.Context, chat, text string, buttons [][]Button) error {
	parts := chunks(text)
	for i, p := range parts {
		payload := map[string]any{"chat_id": chat, "text": p}
		if i == len(parts)-1 && len(buttons) > 0 {
			payload["reply_markup"] = map[string]any{"inline_keyboard": buttons}
		}
		if e := b.call(ctx, "sendMessage", payload, nil); e != nil {
			return e
		}
	}
	return nil
}
func options(resp Response, k string, offset int) (string, [][]Button) {
	if len(resp.Options) == 0 {
		return resp.Message + "\nبخش آزادی از این نوع باقی نمانده است.", menu()
	}
	if offset < 0 || offset >= len(resp.Options) {
		offset = 0
	}
	end := min(offset+8, len(resp.Options))
	var buttons [][]Button
	for _, o := range resp.Options[offset:end] {
		buttons = append(buttons, []Button{{o.Label, fmt.Sprintf("reserve:%s:%d:%d:%d", k, resp.Cycle, o.Number, o.Start)}})
	}
	var nav []Button
	if offset > 0 {
		nav = append(nav, Button{"قبلی", fmt.Sprintf("list:%s:%d", k, max(0, offset-8))})
	}
	if end < len(resp.Options) {
		nav = append(nav, Button{"بعدی", fmt.Sprintf("list:%s:%d", k, end)})
	}
	if len(nav) > 0 {
		buttons = append(buttons, nav)
	}
	buttons = append(buttons, []Button{{"منوی اصلی", "menu"}})
	return fmt.Sprintf("%s\n%d تا %d از %d\nدر صفحه‌های ناقص فقط محدوده آیات نمایش‌داده‌شده را بخوانید.", resp.Message, offset+1, end, len(resp.Options)), buttons
}
func (b *Bot) handle(ctx context.Context, u Update) error {
	var chat Chat
	var user User
	var data string
	if u.Callback != nil {
		chat = u.Callback.Message.Chat
		user = u.Callback.From
		data = u.Callback.Data
		_ = b.call(ctx, "answerCallbackQuery", map[string]string{"callback_query_id": u.Callback.ID}, nil)
	} else if u.Message != nil {
		chat = u.Message.Chat
		user = u.Message.From
		cmd := strings.Fields(u.Message.Text)
		if len(cmd) == 0 {
			return nil
		}
		switch strings.Split(cmd[0], "@")[0] {
		case "/start", "/menu", "هم‌آیه", "هم‌آیه‌":
			data = "menu"
		case "/report":
			data = "status"
		case "/mine":
			data = "mine"
		default:
			return nil
		}
	} else {
		return nil
	}
	if chat.ID == "" || user.ID == "" {
		return nil
	}
	if chat.Type == "private" {
		return b.send(ctx, string(chat.ID), "لطفاً ربات را به گروه بله اضافه کنید و /start را در گروه بفرستید.", nil)
	}
	q := Request{Group: string(chat.ID), User: string(user.ID), Name: strings.TrimSpace(user.First + " " + user.Last), Event: strconv.FormatInt(u.ID, 10)}
	if q.Name == "" {
		q.Name = "کاربر " + q.User
	}
	if utf8.RuneCountInString(q.Name) > 50 {
		q.Name = string([]rune(q.Name)[:50])
	}
	parts := strings.Split(data, ":")
	q.Action = parts[0]
	offset := 0
	switch q.Action {
	case "menu":
		q.Action = "status"
	case "status", "mine":
	case "list":
		if len(parts) != 3 || labels[parts[1]] == "" {
			return nil
		}
		q.Kind = parts[1]
		offset, _ = strconv.Atoi(parts[2])
	case "reserve":
		if len(parts) != 5 || labels[parts[1]] == "" {
			return nil
		}
		q.Kind = parts[1]
		var e error
		q.Cycle, e = strconv.Atoi(parts[2])
		if e != nil {
			return nil
		}
		q.Number, e = strconv.Atoi(parts[3])
		if e != nil {
			return nil
		}
		q.ID, e = strconv.Atoi(parts[4])
		if e != nil {
			return nil
		}
	case "read", "cancel":
		if len(parts) != 2 {
			return nil
		}
		var e error
		q.ID, e = strconv.Atoi(parts[1])
		if e != nil {
			return nil
		}
	default:
		return nil
	}
	var res Response
	if e := b.backend(ctx, "POST", "/api/action", q, &res); e != nil {
		return e
	}
	text, buttons := res.Message, menu()
	if res.Cycle == 0 {
		return b.send(ctx, q.Group, text, nil)
	}
	if data == "menu" {
		text = "به هم‌آیه خوش آمدید!\n" + text
	}
	if q.Action == "list" {
		text, buttons = options(res, q.Kind, offset)
	}
	if q.Action == "mine" {
		buttons = nil
		for _, v := range res.Entries {
			if v.Status == "reserved" {
				text += fmt.Sprintf("\n%s — %d آیه", v.Label, v.End-v.Start)
				buttons = append(buttons, []Button{{fmt.Sprintf("خواندم: %s %d", labels[v.Kind], v.Number), fmt.Sprintf("read:%d", v.ID)}, {"انصراف", fmt.Sprintf("cancel:%d", v.ID)}})
			}
		}
		if len(buttons) == 0 {
			text += "\nرزرو فعال ندارید."
		}
		buttons = append(buttons, []Button{{"منوی اصلی", "menu"}})
	}
	return b.send(ctx, q.Group, text, buttons)
}
func (b *Bot) outbox(ctx context.Context) {
	var msgs []Outbox
	if e := b.backend(ctx, "GET", "/api/outbox", nil, &msgs); e != nil {
		log.Print(e)
		return
	}
	for _, m := range msgs {
		if e := b.send(ctx, m.Group, m.Message, menu()); e != nil {
			log.Print(e)
			continue
		}
		if e := b.backend(ctx, "POST", "/api/ack", map[string]int{"ID": m.ID}, nil); e != nil {
			log.Print(e)
		}
	}
}
func main() {
	token, addr, key := os.Getenv("BALE_TOKEN"), os.Getenv("BACKEND_URL"), os.Getenv("BOT_API_KEY")
	if token == "" || addr == "" || len(key) < 24 {
		log.Fatal("Configure BALE_TOKEN, BACKEND_URL and BOT_API_KEY")
	}
	b := &Bot{strings.TrimRight(env("BALE_API_BASE", "https://tapi.bale.ai"), "/") + "/bot" + token, strings.TrimRight(addr, "/"), key, &http.Client{Timeout: 45 * time.Second}}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	var offset int64
	var lastPoll atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if time.Now().Unix()-lastPoll.Load() > 120 {
			http.Error(w, "polling unavailable", 503)
			return
		}
		fmt.Fprint(w, "ok")
	})
	h := &http.Server{Addr: ":" + env("PORT", "8080"), Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if e := h.ListenAndServe(); e != nil && !errors.Is(e, http.ErrServerClosed) {
			log.Print(e)
		}
	}()
	defer h.Close()
	// Long polling requires no existing webhook. Disable it explicitly only when requested.
	if env("DELETE_WEBHOOK", "false") == "true" {
		if e := b.call(ctx, "deleteWebhook", map[string]any{}, nil); e != nil {
			log.Fatal(e)
		}
	}
	go func() {
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				b.outbox(ctx)
			}
		}
	}()
	for ctx.Err() == nil {
		var updates []Update
		e := b.call(ctx, "getUpdates", map[string]any{"offset": offset, "timeout": 25}, &updates)
		if e != nil {
			log.Print(e)
			select {
			case <-ctx.Done():
				return
			case <-time.After(4 * time.Second):
			}
			continue
		}
		lastPoll.Store(time.Now().Unix())
		for _, u := range updates {
			if e = b.handle(ctx, u); e != nil {
				log.Print(e)
				break
			}
			offset = u.ID + 1
		}
		if e != nil || len(updates) == 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}
