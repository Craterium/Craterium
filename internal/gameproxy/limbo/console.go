package limbo

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The console for ops: lines of the starting server, as chat messages in the
// void world or the last few in the waiting room's dialog.

const (
	// consoleRecent is how many earlier lines an op sees on joining.
	consoleRecent = 10
	// consolePerSecond bounds the chat lines per second; a start-up prints
	// bursts of hundreds (plugin loading), the rest is counted as skipped.
	consolePerSecond = 20
	// dialogLines is how many lines the waiting room's dialog shows.
	dialogLines  = 8
	maxLineRunes = 300
)

type console struct {
	lines   <-chan string
	recent  []string
	sent    int // this second
	skipped int
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// cleanLine removes color codes and control characters and shortens long lines.
func cleanLine(s string) string {
	s = ansiRe.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) || r == '§' {
			return -1
		}
		return r
	}, s)
	s = strings.TrimRight(s, " ")
	if utf8.RuneCountInString(s) > maxLineRunes {
		s = string([]rune(s)[:maxLineRunes]) + "…"
	}
	return s
}

// lineColor picks a chat color by the log level in the line.
func lineColor(s string) string {
	switch {
	case strings.Contains(s, "ERROR") || strings.Contains(s, "FATAL") || strings.Contains(s, "SEVERE"):
		return "red"
	case strings.Contains(s, "WARN"):
		return "yellow"
	default:
		return "gray"
	}
}

func (c *console) remember(l string) {
	c.recent = append(c.recent, l)
	if len(c.recent) > consoleRecent {
		c.recent = c.recent[len(c.recent)-consoleRecent:]
	}
}

// chat is the system chat payload: a text component, not the action bar.
func chat(text, color string) []byte {
	return append(nbtComponent(text, color), 0)
}

// skippedNote returns the "lines skipped" message of the past second, if any,
// and starts a new second.
func (c *console) tick() string {
	n := c.skipped
	c.sent, c.skipped = 0, 0
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("… %d more lines (the panel's console has them all)", n)
}

// take reports whether a new line may go to chat now.
func (c *console) take() bool {
	if c.sent >= consolePerSecond {
		c.skipped++
		return false
	}
	c.sent++
	return true
}

// consoleLines is the console's channel, nil (never ready) without one.
func consoleLines(c *console) <-chan string {
	if c == nil {
		return nil
	}
	return c.lines
}
