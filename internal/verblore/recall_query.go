package verblore

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Keep literal queries and identifiers verbatim. For English questions, drop
// grammatical glue from the lexical query; the embedding still sees the original.
var glue = func() map[string]bool {
	set := map[string]bool{}
	for _, t := range strings.Fields("a an the and or if of by from with for into to at on in as about that this those these then there what whats when where why which who whom how whose was were do does did am are is be being been have has had can could would should will i we me us you my our your it its their they he his she her him them s t that than please tell remind some any much many") {
		set[t] = true
	}
	return set
}()

func lexicalTokens(query string) ([]string, bool) {
	words := strings.Fields(tokens(query, true))
	if len(words) < 4 || strings.ContainsAny(query, "`\"") || strings.IndexFunc(query, func(r rune) bool { return unicode.Is(unicode.Han, r) }) >= 0 {
		return words, false
	}
	head := words[0]
	if !strings.Contains(query, "?") && !glue[head] {
		return words, false
	}
	out := make([]string, 0, len(words))
	for _, word := range words {
		if !glue[word] {
			out = append(out, word)
		}
	}
	if len(out) < 2 {
		return words, false
	}
	return out, true
}

// Natural Chinese questions don't have spaces. Keep the exact query for
// verbatim matches and embeddings, but don't ask FTS for pairs straddling
// grammatical boundaries. Codes, dates and quoted searches stay literal.
var zhQuestion = regexp.MustCompile(`[？?]|为什么|什么|怎么|如何|哪[些位项个里种天次年]|多少|多久|多长|谁|几[天点年月次]|是否|有没有|能不能|记不记得|还记得|帮我回忆|请问|[吗呢]$`)
var zhBoundary = regexp.MustCompile(`为什么|什么时候|什么|多少|怎么|怎样|如何|哪里|哪些|哪位|哪个|哪次|哪种|多久|有没有|是不是|是否|能不能|可不可以|要不要|一开始|还记得|记不记得|请帮我|请问|我想知道|告诉我|按照|关于|提到过|提到|说过|约定了|决定了|上次|以前|之前|现在|目前|当时|当初|后来|最后|最终|最初|到底|已经|应该|这个|那个|这次|这件事|的话|我们|你们|他们|[你我他她它谁的了吗呢是与和就还把被给向或跟]|[^\p{Han}\p{L}\p{N}]+`)

func zhPhrases(query string) []string {
	if !zhQuestion.MatchString(query) || !strings.ContainsFunc(query, func(r rune) bool { return unicode.Is(unicode.Han, r) }) || strings.ContainsAny(query, "\x60\"“”「」") {
		return nil
	}
	out := []string{}
	for _, v := range zhBoundary.Split(query, -1) {
		if v == "" || utf8.RuneCountInString(v) == 1 && strings.ContainsFunc(v, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
			continue
		}
		out = append(out, v)
	}
	return out
}
func phraseScore(phrases []string, target string) (float64, int) {
	best, total := 0, 0
	for _, v := range phrases {
		if strings.Contains(target, v) {
			n := utf8.RuneCountInString(v)
			best = max(best, n)
			total += min(n, 6)
		}
	}
	return min(0.23, 0.023*float64(total+best)), best
}
