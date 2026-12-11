package redisql

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/haloka/TableFold/internal/i18n"
)

// RedisCommand represents one parsed redis-cli command line with binary-safe byte arguments.
type RedisCommand struct {
	Name    string   `json:"name"`
	Args    [][]byte `json:"args"`
	RawText string   `json:"rawText"`
	Line    int      `json:"line"`
}

// ArgStrings returns Args converted to Go strings (may contain raw bytes).
func (c RedisCommand) ArgStrings() []string {
	out := make([]string, len(c.Args))
	for i, a := range c.Args {
		out[i] = string(a)
	}
	return out
}

// ParseScript parses a multi-line redis-cli script into RedisCommands.
func ParseScript(script string) ([]RedisCommand, error) {
	return ParseScriptWithLocale(script, i18n.LocaleEN)
}

// ParseScriptWithLocale parses a redis-cli script with localized error reporting.
func ParseScriptWithLocale(script string, loc i18n.Locale) ([]RedisCommand, error) {
	// Join trailing backslash continuations while preserving logical line numbers.
	lines := strings.Split(strings.ReplaceAll(script, "\r\n", "\n"), "\n")
	type logicalLine struct {
		startLine int
		text      string
	}
	var joined []logicalLine
	var buf strings.Builder
	bufStart := 0
	for idx, rawLine := range lines {
		ln := idx + 1
		trimmedRight := strings.TrimRight(rawLine, " \t")
		if buf.Len() == 0 {
			trimmed := strings.TrimSpace(rawLine)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "--") {
				continue
			}
			bufStart = ln
		}
		if strings.HasSuffix(trimmedRight, `\`) && !strings.HasSuffix(trimmedRight, `\\`) {
			buf.WriteString(strings.TrimSuffix(trimmedRight, `\`))
			buf.WriteByte(' ')
			continue
		}
		buf.WriteString(rawLine)
		joined = append(joined, logicalLine{startLine: bufStart, text: buf.String()})
		buf.Reset()
	}
	if buf.Len() > 0 {
		joined = append(joined, logicalLine{startLine: bufStart, text: buf.String()})
	}

	out := make([]RedisCommand, 0, len(joined))
	for _, jl := range joined {
		toks, err := tokenizeLine(jl.text, jl.startLine, loc)
		if err != nil {
			return nil, err
		}
		if len(toks) == 0 {
			continue
		}
		name := strings.ToUpper(string(toks[0]))
		out = append(out, RedisCommand{
			Name:    name,
			Args:    toks[1:],
			RawText: strings.TrimSpace(jl.text),
			Line:    jl.startLine,
		})
	}
	return out, nil
}

func tokenizeLine(line string, lineNo int, loc i18n.Locale) ([][]byte, error) {
	var tokens [][]byte
	i := 0
	n := len(line)
	for i < n {
		for i < n && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		if line[i] == '#' || (line[i] == '-' && i+1 < n && line[i+1] == '-') {
			break
		}

		var cur []byte
		if line[i] == '"' {
			i++
			closed := false
			for i < n {
				c := line[i]
				if c == '"' {
					closed = true
					i++
					break
				}
				if c == '\\' && i+1 < n {
					i++
					esc := line[i]
					switch esc {
					case 'n':
						cur = append(cur, '\n')
					case 'r':
						cur = append(cur, '\r')
					case 't':
						cur = append(cur, '\t')
					case 'a':
						cur = append(cur, '\a')
					case 'b':
						cur = append(cur, '\b')
					case '"', '\\':
						cur = append(cur, esc)
					case 'x':
						if i+2 < n {
							if b, err := strconv.ParseUint(line[i+1:i+3], 16, 8); err == nil {
								cur = append(cur, byte(b))
								i += 3
								continue
							}
						}
						cur = append(cur, 'x')
					default:
						cur = append(cur, esc)
					}
					i++
					continue
				}
				cur = append(cur, c)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "redisql.parse_unterminated_quote", lineNo))
			}
			tokens = append(tokens, cur)
			continue
		}

		if line[i] == '\'' {
			i++
			closed := false
			for i < n {
				c := line[i]
				if c == '\'' {
					closed = true
					i++
					break
				}
				if c == '\\' && i+1 < n && (line[i+1] == '\'' || line[i+1] == '\\') {
					cur = append(cur, line[i+1])
					i += 2
					continue
				}
				cur = append(cur, c)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("%s", i18n.TLocale(loc, "redisql.parse_unterminated_quote", lineNo))
			}
			tokens = append(tokens, cur)
			continue
		}

		start := i
		for i < n && line[i] != ' ' && line[i] != '\t' {
			i++
		}
		tokens = append(tokens, []byte(line[start:i]))
	}
	return tokens, nil
}

// FormatRedisCliArg formats arbitrary bytes cleanly for redis-cli display, quoting only when needed.
func FormatRedisCliArg(raw []byte) string {
	if len(raw) == 0 || HasBinaryBytes(raw) {
		return EscapeRedisArg(raw)
	}
	s := string(raw)
	if strings.HasPrefix(s, "#") || strings.HasPrefix(s, "--") || strings.ContainsAny(s, " \t\r\n\"'\\") {
		return EscapeRedisArg(raw)
	}
	return s
}

// EscapeRedisArg formats arbitrary bytes as a redis-cli double-quoted string with \xHH escapes for binary bytes.
func EscapeRedisArg(raw []byte) string {
	var b strings.Builder
	b.WriteByte('"')
	if utf8.Valid(raw) {
		for _, r := range string(raw) {
			switch r {
			case '"':
				b.WriteString(`\"`)
			case '\\':
				b.WriteString(`\\`)
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				if r < 0x20 || r == 0x7f {
					fmt.Fprintf(&b, `\x%02x`, byte(r))
				} else {
					b.WriteRune(r)
				}
			}
		}
	} else {
		for _, c := range raw {
			switch c {
			case '"':
				b.WriteString(`\"`)
			case '\\':
				b.WriteString(`\\`)
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				if c < 0x20 || c >= 0x7f {
					fmt.Fprintf(&b, `\x%02x`, c)
				} else {
					b.WriteByte(c)
				}
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// HasBinaryBytes reports whether raw is invalid UTF-8 or contains non-whitespace ASCII control characters.
func HasBinaryBytes(raw []byte) bool {
	if !utf8.Valid(raw) {
		return true
	}
	for _, b := range raw {
		if b < 0x20 && b != '\n' && b != '\r' && b != '\t' {
			return true
		}
		if b == 0x7f {
			return true
		}
	}
	return false
}
