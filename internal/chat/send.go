package chat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MaxText bounds a message from the panel.
const MaxText = 256

// maxSender bounds the panel user's name in a message.
const maxSender = 32

// Errors of CleanText.
var (
	ErrEmpty   = errors.New("the message is empty")
	ErrTooLong = fmt.Errorf("messages are at most %d characters", MaxText)
	ErrText    = errors.New("the message must be one line of text without control characters")
)

// bad reports characters a message may not contain: control and format
// characters, line and paragraph separators (they would end or split the
// console command), and "§", which the client reads as a color code.
func bad(r rune) bool {
	return r == '§' || r == utf8.RuneError || unicode.IsControl(r) ||
		unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
}

// CleanText trims a message and checks it is one line of at most MaxText
// printable characters.
func CleanText(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", ErrText
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ErrEmpty
	}
	if utf8.RuneCountInString(s) > MaxText {
		return "", ErrTooLong
	}
	if strings.ContainsFunc(s, bad) {
		return "", ErrText
	}
	return s, nil
}

// SenderName is how a panel user appears in the game: the display name (or
// the username), without characters CleanText refuses and without the
// brackets that frame it, at most 32 characters.
func SenderName(display, username string) string {
	clean := func(s string) string {
		s = strings.Map(func(r rune) rune {
			if bad(r) || r == '<' || r == '>' {
				return -1
			}
			return r
		}, s)
		s = strings.Join(strings.Fields(s), " ")
		if r := []rune(s); len(r) > maxSender {
			s = strings.TrimSpace(string(r[:maxSender]))
		}
		return s
	}
	if n := clean(display); n != "" {
		return n
	}
	if n := clean(username); n != "" {
		return n
	}
	return "panel"
}

// textPart is one part of a JSON text component. Only literal text and a
// color: no click or hover events, no selectors, no translations.
type textPart struct {
	Text  string     `json:"text"`
	Color string     `json:"color,omitempty"`
	Extra []textPart `json:"extra,omitempty"`
}

// Tellraw builds the command that shows text from sender to every player:
//
//	[Panel] <sender> text
//
// sender and text must have passed SenderName and CleanText; Tellraw checks
// again and refuses anything else. The component is JSON (read as SNBT since
// 1.21.5, which takes the same quoted strings): a single compound with an
// "extra" list of plain text parts, so player input can only ever be the value
// of a "text" field. Named colors work on every version.
func Tellraw(sender, text string) (string, error) {
	if _, err := CleanText(text); err != nil {
		return "", err
	}
	if sender == "" || sender != SenderName(sender, "") {
		return "", errors.New("invalid sender name")
	}
	c := textPart{Text: "", Extra: []textPart{
		{Text: "[Panel] ", Color: "aqua"},
		{Text: "<" + sender + "> ", Color: "dark_aqua"},
		{Text: text, Color: "white"},
	}}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	// "<" stays "<", not "<": older SNBT readers know no \u escapes
	enc.SetEscapeHTML(false)
	if err := enc.Encode(c); err != nil {
		return "", err
	}
	return "tellraw @a " + strings.TrimSpace(b.String()), nil
}

// The console line of a panel message: a gray time, a blue [Panel] tag, then
// "<sender> text". Parse recognises exactly this shape (the escape codes
// included); a server's own output starts with its log prefix, and players
// cannot send escape characters, so nobody else can produce it.
const (
	echoTime  = "\x1b[38;2;148;157;148m"
	echoTag   = "\x1b[38;2;85;170;255m[Panel]\x1b[0m"
	echoReset = "\x1b[0m"
)

// EchoLine is what the console shows for a message sent from the panel.
func EchoLine(sender, text string, at time.Time) string {
	return echoTime + "[" + at.Format("15:04:05") + "] " + echoTag + " <" + sender + "> " + text + echoReset
}

// Colors Broadcast accepts: named colors work on every version.
var broadcastColors = map[string]bool{"gold": true, "yellow": true, "red": true, "white": true, "aqua": true}

// Broadcast builds a command that shows text from the panel to every player,
// without a sender: "tellraw @a {...}" in chat, or "title @a actionbar {...}"
// above the hotbar. text must pass CleanText (checked again here); the
// component is one plain "text" field in a named color, so the text can never
// be anything but literal text. tellraw takes JSON since 1.7.2 and SNBT, which
// reads the same quoted strings, since 1.21.5; the action bar exists since
// 1.11.
func Broadcast(text, color string, actionbar bool) (string, error) {
	clean, err := CleanText(text)
	if err != nil {
		return "", err
	}
	if !broadcastColors[color] {
		return "", errors.New("invalid color")
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(textPart{Text: clean, Color: color}); err != nil {
		return "", err
	}
	if actionbar {
		return "title @a actionbar " + strings.TrimSpace(b.String()), nil
	}
	return "tellraw @a " + strings.TrimSpace(b.String()), nil
}

// Say builds the plain "say" command, for servers that may not know
// tellraw (unknown or very old versions). text must pass CleanText.
func Say(text string) (string, error) {
	clean, err := CleanText(text)
	if err != nil {
		return "", err
	}
	return "say " + clean, nil
}
