package verblore

import (
	"errors"
	"io"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/html"
)

func geminiActivity(o object) bool {
	if sourceByName(first(o, "header")) == "Gemini" {
		return true
	}
	for _, v := range list(o["products"]) {
		if sourceByName(str(v)) == "Gemini" {
			return true
		}
	}
	return false
}
func (b *batch) activityJSON(o object, name string) error {
	prompt := first(o, "prompt", "query")
	if prompt == "" {
		prompt = promptText(first(o, "title"))
	}
	response := first(o, "response", "answer", "description")
	if strings.Contains(response, "<") && strings.Contains(response, ">") {
		if page, err := html.Parse(strings.NewReader(response)); err == nil {
			response = visibleHTML(page)
		}
	}
	return b.activity(name, prompt, response, first(o, "time", "timestamp"))
}

var promptPrefix = regexp.MustCompile(`(?i)^(?:prompted|asked|提问了?|已提问|提示了?|输入了?|发送了提示|向\s*Gemini\s*提问)[\s:：]*`)

func promptText(s string) string {
	s = strings.TrimSpace(strings.NewReplacer("\u00a0", " ", "\u202f", " ").Replace(s))
	if !promptPrefix.MatchString(s) {
		return ""
	}
	return strings.TrimSpace(promptPrefix.ReplaceAllString(s, ""))
}
func (b *batch) activity(name, prompt, reply, ts string) error {
	prompt = trimContent(prompt, b.kind)
	if prompt == "" {
		b.result.Empty++
		return nil
	}
	at, _ := parseTime(ts)
	messages := []Message{{Role: "user", Text: prompt, At: at}}
	if reply = trimContent(reply, b.kind); reply != "" {
		messages = append(messages, Message{Role: "assistant", Text: reply})
	}
	key := ts
	if at != "" {
		key = at
	}
	return b.conversation(name, "Gemini", "activity:"+key+"\x00"+prompt, "", at, at, messages)
}

func visibleHTML(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.TextNode {
			b.WriteString(node.Data)
			return
		}
		if node.Type == html.ElementNode {
			switch node.Data {
			case "style", "script", "template", "noscript", "head", "svg":
				return
			case "br":
				b.WriteByte('\n')
			case "p", "li", "tr", "pre", "h1", "h2", "h3", "h4", "div":
				b.WriteByte('\n')
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
		switch node.Data {
		case "td", "th":
			b.WriteByte('\t')
		case "p", "li", "tr", "pre", "div":
			b.WriteByte('\n')
		}
	}
	walk(n)
	return strings.TrimSpace(b.String())
}

var clockLine = regexp.MustCompile(`^(?:[[:alpha:]]{3,9} \d{1,2},? \d{4}|\d{1,2} [[:alpha:]]+ \d{4}|\d{4}[-年/]\d{1,2}[-月/]\d{1,2}日?).{0,12}\d{1,2}:\d{2}.*$`)

func activityTime(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	zone := s[strings.LastIndex(s, " ")+1:]
	tz, ok := map[string]int{"UTC": 0, "GMT": 0, "PST": -8, "PDT": -7, "EST": -5, "EDT": -4, "JST": 9, "HKT": 8, "SGT": 8, "GMT+08:00": 8, "GMT+8": 8}[zone]
	if !ok {
		return s
	}
	raw := strings.TrimSpace(strings.TrimSuffix(s, zone))
	for _, fmt := range []string{"Jan 2, 2006, 3:04:05 PM", "Jan 2, 2006, 15:04:05", "2006年1月2日 15:04:05", "2 Jan 2006, 15:04:05"} {
		if t, err := time.ParseInLocation(fmt, raw, time.FixedZone(zone, tz*3600)); err == nil {
			return t.UTC().Format(time.RFC3339)
		}
	}
	return s
}
func hasClass(n *html.Node, c string) bool {
	for _, a := range n.Attr {
		if a.Key == "class" {
			for _, token := range strings.Fields(a.Val) {
				if token == c {
					return true
				}
			}
		}
	}
	return false
}
func (b *batch) activityPage(r io.Reader, name string) error {
	root, err := html.Parse(r)
	if err != nil {
		return err
	}
	found := 0
	var visit func(*html.Node) error
	visit = func(n *html.Node) error {
		if hasClass(n, "outer-cell") {
			var header string
			var cells []string
			var find func(*html.Node)
			find = func(v *html.Node) {
				if hasClass(v, "header-cell") {
					header = visibleHTML(v)
					return
				}
				if hasClass(v, "content-cell") && !hasClass(v, "mdl-typography--caption") {
					if raw := visibleHTML(v); raw != "" {
						cells = append(cells, raw)
					}
					return
				}
				for child := v.FirstChild; child != nil; child = child.NextSibling {
					find(child)
				}
			}
			find(n)
			if sourceByName(header) != "Gemini" || len(cells) == 0 {
				return nil
			}
			lines := strings.Split(cells[0], "\n")
			for i, line := range lines {
				normalized := strings.Join(strings.Fields(line), " ")
				if !clockLine.MatchString(normalized) {
					continue
				}
				q := promptText(strings.Join(lines[:i], "\n"))
				a := strings.TrimSpace(strings.Join(lines[i+1:], "\n"))
				if q == "" {
					b.result.Empty++
					return nil
				}
				found++
				return b.activity(name, q, a, activityTime(normalized))
			}
			b.result.Empty++
			return nil
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			if err := visit(child); err != nil {
				return err
			}
		}
		return nil
	}
	if err = visit(root); err != nil {
		return err
	}
	if found == 0 {
		return errors.New("没有识别到 Gemini 活动，请选择 Takeout 中 Gemini Apps 的 MyActivity.html 或 JSON")
	}
	return nil
}
