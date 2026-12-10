package progress

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func collect() (*[]Progress, Func) {
	var mu sync.Mutex
	var got []Progress
	return &got, func(p Progress) {
		mu.Lock()
		got = append(got, p)
		mu.Unlock()
	}
}

func TestMeterThrottles(t *testing.T) {
	got, fn := collect()
	c := &clock{t: time.Unix(1000, 0)}
	m := New(fn, "Archiving", Bytes, 1000)
	m.now = c.now
	m.Add(10) // first report goes out at once
	for range 50 {
		c.t = c.t.Add(10 * time.Millisecond) // 500 ms in 50 steps
		m.Add(10)
	}
	m.Finish()
	// first, at 250 ms, at 500 ms, final
	if n := len(*got); n < 3 || n > 4 {
		t.Fatalf("%d reports, want 3 or 4: %+v", n, *got)
	}
	last := (*got)[len(*got)-1]
	if last.Done != 1000 || last.Total != 1000 || last.Label != "Archiving" || last.Unit != Bytes {
		t.Fatalf("final report %+v", last)
	}
	if f := last.Fraction(); f != 1 {
		t.Fatalf("fraction %v", f)
	}
}

func TestMeterRate(t *testing.T) {
	got, fn := collect()
	c := &clock{t: time.Unix(1000, 0)}
	m := New(fn, "", Bytes, 0)
	m.now = c.now
	m.Add(0)
	for range 5 {
		c.t = c.t.Add(time.Second)
		m.Add(100)
	}
	m.Flush()
	last := (*got)[len(*got)-1]
	if last.Rate < 99 || last.Rate > 101 {
		t.Fatalf("rate %v, want about 100/s", last.Rate)
	}
	if last.Fraction() != -1 {
		t.Fatal("unknown total must give -1")
	}
}

func TestMeterLabelChangeReportsAtOnce(t *testing.T) {
	got, fn := collect()
	c := &clock{t: time.Unix(1000, 0)}
	m := New(fn, "a", Entries, 0)
	m.now = c.now
	m.Add(1)
	m.Add(1) // throttled
	m.SetLabel("b")
	m.Add(1) // label changed: goes out
	if len(*got) != 2 || (*got)[1].Label != "b" || (*got)[1].Done != 3 {
		t.Fatalf("reports %+v", *got)
	}
}

func TestContextAndReaders(t *testing.T) {
	if FromContext(context.Background(), "", Bytes, 1).Active() {
		t.Fatal("no reporter: meter must be inactive")
	}
	got, fn := collect()
	ctx := With(context.Background(), fn)
	m := FromContext(ctx, "copy", Bytes, 11)
	var buf bytes.Buffer
	if _, err := io.Copy(m.Writer(&buf), m.Reader(strings.NewReader("hello world"))); err != nil {
		t.Fatal(err)
	}
	m.Finish()
	// counted twice (reader and writer): 22 done of 11 total
	if last := (*got)[len(*got)-1]; last.Done != 22 || last.Fraction() != 1 {
		t.Fatalf("last %+v", last)
	}
	var nilMeter *Meter
	nilMeter.Add(1) // must not panic
	nilMeter.Finish()
	if With(ctx, nil) == nil || From(With(ctx, nil)) != nil {
		t.Fatal("With(nil) must remove the reporter")
	}
}

func TestThrottle(t *testing.T) {
	got, fn := collect()
	th := Throttle(fn, time.Hour)
	th(Progress{Label: "a", Done: 1, Total: 10})
	th(Progress{Label: "a", Done: 2, Total: 10}) // dropped
	th(Progress{Label: "b", Done: 3, Total: 10}) // new label
	th(Progress{Label: "b", Done: 4, Total: 10}) // dropped
	th(Progress{Label: "b", Done: 10, Total: 10})
	if len(*got) != 3 || (*got)[2].Done != 10 {
		t.Fatalf("reports %+v", *got)
	}
	if Throttle(nil, time.Second) != nil {
		t.Fatal("nil in, nil out")
	}
}

func TestLayersAggregate(t *testing.T) {
	got, fn := collect()
	m := New(fn, "", Bytes, 0)
	m.every = 0
	l := NewLayers(m)
	l.Update("21-jre", "Pulling from library/eclipse-temurin", 0, 0) // not a layer
	l.Update("base", "Already exists", 0, 0)
	l.Update("a", "Pulling fs layer", 0, 0)
	l.Update("b", "Pulling fs layer", 0, 0)
	l.Update("a", "Downloading", 50, 100)
	last := (*got)[len(*got)-1]
	if last.Total != 0 || last.Done != 50 {
		t.Fatalf("b has no size yet: total must be unknown, got %+v", last)
	}
	l.Update("b", "Downloading", 100, 300)
	last = (*got)[len(*got)-1]
	if last.Total != 800 || last.Done != 150 || last.Label != "Downloading the image" {
		t.Fatalf("both sizes known: %+v", last)
	}
	l.Update("a", "Download complete", 0, 0)
	l.Update("b", "Download complete", 0, 0)
	l.Update("a", "Extracting", 100, 100)
	last = (*got)[len(*got)-1]
	if last.Done != 500 || last.Label != "Unpacking the image" {
		t.Fatalf("extracting: %+v", last)
	}
	l.Update("a", "Pull complete", 0, 0)
	l.Update("b", "Pull complete", 0, 0)
	last = (*got)[len(*got)-1]
	if last.Done != 800 || last.Total != 800 {
		t.Fatalf("complete: %+v", last)
	}
	// never backwards while both are known
	prev := int64(0)
	for _, p := range *got {
		if p.Total == 800 && p.Done < prev {
			t.Fatalf("went backwards: %+v", *got)
		}
		if p.Total == 800 {
			prev = p.Done
		}
	}
}
