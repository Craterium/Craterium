package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScrubLog(t *testing.T) {
	in := "[12:00:05 INFO]: Steve[/203.0.113.7:51234] logged in\n" +
		"[12:00:06 INFO]: Alex[/[2001:db8::1]:4000] logged in\n" +
		"[12:00:07 INFO]: local [/::1] and fe80::1%eth0\n" +
		"\x1b[38;2;155;209;75m[craterium]\x1b[0m Reconnected\n" +
		"Loading minecraft:stone at 1.21.4, done in 0:00:12, version 26.1.2"
	out := scrubLog(in)
	for _, leak := range []string{"\x1b", "203.0.113.7", "2001:db8::1", "::1]", "fe80::1"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q left in:\n%s", leak, out)
		}
	}
	for _, keep := range []string{"[12:00:05 INFO]", "minecraft:stone", "1.21.4", "0:00:12", "26.1.2"} {
		if !strings.Contains(out, keep) {
			t.Errorf("%q removed:\n%s", keep, out)
		}
	}
}

func TestTailLog(t *testing.T) {
	var b strings.Builder
	for i := 0; i < shareMaxLines+10; i++ {
		b.WriteString("line\n")
	}
	out, cut := tailLog(b.String())
	if !cut || strings.Count(out, "\n") >= shareMaxLines {
		t.Fatalf("cut=%v lines=%d", cut, strings.Count(out, "\n"))
	}
	if out, cut := tailLog("short\n"); cut || out != "short\n" {
		t.Fatal("short log changed")
	}
}

func TestUploadLog(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/1/log" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		got = r.FormValue("content")
		if got == "" {
			w.Write([]byte(`{"success":false,"error":"Required POST argument 'content' is empty."}`))
			return
		}
		w.Write([]byte(`{"success":true,"id":"abc","url":"https://mclo.gs/abc","raw":"https://api.mclo.gs/1/raw/abc"}`))
	}))
	defer srv.Close()
	link, err := uploadLog(context.Background(), srv.URL, "hello & bye")
	if err != nil || link != "https://mclo.gs/abc" || got != "hello & bye" {
		t.Fatalf("%q %v %q", link, err, got)
	}
	if _, err := uploadLog(context.Background(), srv.URL, ""); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty: %v", err)
	}
}
