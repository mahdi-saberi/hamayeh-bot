package main

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestChunks(t *testing.T) {
	s := strings.Repeat("آ", 7501)
	p := chunks(s)
	if strings.Join(p, "") != s || len(p) != 3 {
		t.Fatal("broken chunks")
	}
	for _, x := range p {
		if utf8.RuneCountInString(x) > 3000 {
			t.Fatal("too long")
		}
	}
}
func TestIDs(t *testing.T) {
	for _, raw := range []string{`{"id":-123}`, `{"id":"-123"}`} {
		var c Chat
		if e := json.Unmarshal([]byte(raw), &c); e != nil || c.ID != "-123" {
			t.Fatal(c, e)
		}
	}
}
func TestOptionCallback(t *testing.T) {
	_, bs := options(Response{Cycle: 2, Options: []Option{{1, 0, 7, "صفحه ۱"}}}, "page", 0)
	if bs[0][0].Data != "reserve:page:2:1:0" {
		t.Fatal(bs)
	}
}
