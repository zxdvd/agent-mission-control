package managerchat

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	recentHistoryBudget = 40 << 10
	olderHistoryBudget  = 12 << 10
)

// Retain complete recent exchanges within an encoded byte budget. Older
// original exchanges remain on disk; recover relevant excerpts and the first
// exchange within a separate budget so a long conversation retains its context.
func loadReasoningHistory(ctx context.Context, q reader, before int64, text, detailWork string) ([]Turn, error) {
	const batchSize = 24
	turns := make([]Turn, 0, batchSize)
	budget := recentHistoryBudget
	for {
		batch, err := listTurns(ctx, q, before, batchSize, detailWork, turnFields)
		if err != nil {
			return nil, err
		}
		for _, turn := range batch {
			if len(turns) == 0 {
				turn = excerptTurn(turn, recentHistoryBudget)
			}
			size := historyBytes(turn)
			if size > budget {
				older, err := relevantHistory(ctx, q, before, text, detailWork)
				if err != nil {
					return nil, err
				}
				turns = append(turns, older...)
				slices.SortFunc(turns, func(a, b Turn) int { return cmp.Compare(a.Sequence, b.Sequence) })
				return turns, nil
			}
			turns = append(turns, turn)
			budget -= size
			before = turn.Sequence
		}
		if len(batch) < batchSize {
			slices.Reverse(turns)
			return turns, nil
		}
	}
}

func historyBytes(turn Turn) int {
	encoded, _ := json.Marshal(turn)
	return len(encoded) + 1
}

func excerptTurn(turn Turn, budget int) Turn {
	for historyBytes(turn) > budget {
		longest := &turn.Text
		for _, field := range []*string{&turn.Reply, &turn.RunSummary, &turn.RunError, &turn.WorkTitle} {
			if len(*field) > len(*longest) {
				longest = field
			}
		}
		if len(*longest) <= 12 {
			break
		}
		*longest = historyExcerpt(*longest, len(*longest)/2)
	}
	return turn
}

// Keep both the original request opening and its trailing constraints.
func historyExcerpt(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	if limit <= 8 {
		return ""
	}
	head, tail := limit/2-3, len(text)-(limit/2-3)
	for head > 0 && !utf8.RuneStart(text[head]) {
		head--
	}
	for tail < len(text) && !utf8.RuneStart(text[tail]) {
		tail++
	}
	return text[:head] + "\n…\n" + text[tail:]
}

type historyMatch struct {
	id    string
	score int
}

func relevantHistory(ctx context.Context, q reader, before int64, text, detailWork string) ([]Turn, error) {
	matches, err := historyMatches(ctx, q, before, text, detailWork)
	if err != nil {
		return nil, err
	}
	turns := make([]Turn, 0, len(matches))
	budget := olderHistoryBudget
	for _, match := range matches {
		turn, err := turnByID(ctx, q, match.id)
		if err != nil {
			return nil, err
		}
		turn = excerptTurn(turn, olderHistoryBudget/3)
		size := historyBytes(turn)
		if size <= budget {
			turns = append(turns, turn)
			budget -= size
		}
	}
	return turns, nil
}

func historyMatches(ctx context.Context, q reader, before int64, text, detailWork string) ([]historyMatch, error) {
	terms := historyTerms(text)
	var first string
	err := q.QueryRowContext(ctx, `SELECT id FROM manager_chat_turns
		WHERE sequence<? AND `+detailWorkSQL+`=? AND state IN ('answered','dispatched') ORDER BY sequence LIMIT 1`, before, detailWork).Scan(&first)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	matches := []historyMatch{{id: first}}
	if len(terms) == 0 {
		return matches, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT id,text,`+conversationReply+` FROM manager_chat_turns t
		WHERE sequence<? AND `+detailWorkSQL+`=? AND state IN ('answered','dispatched') ORDER BY sequence DESC LIMIT 512`, before, detailWork)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, messageText, reply string
		if err := rows.Scan(&id, &messageText, &reply); err != nil {
			return nil, err
		}
		if first == id {
			continue
		}
		score := 0
		for term, weight := range historyTerms(messageText + "\n" + reply) {
			if _, found := terms[term]; found {
				score += weight
			}
		}
		if score > 0 {
			matches = append(matches, historyMatch{id: id, score: score})
			slices.SortStableFunc(matches[1:], func(a, b historyMatch) int {
				return cmp.Compare(b.score, a.score)
			})
			if len(matches) > 6 {
				matches = matches[:6]
			}
		}
	}
	return matches, rows.Err()
}

func historyTerms(text string) map[string]int {
	terms := make(map[string]int)
	var word strings.Builder
	var previous rune
	flush := func() {
		if word.Len() >= 3 {
			terms[word.String()] = min(word.Len(), 24)
		}
		word.Reset()
	}
	for _, char := range text {
		switch {
		case unicode.In(char, unicode.Han, unicode.Hiragana, unicode.Katakana):
			flush()
			if previous != 0 {
				terms[string([]rune{previous, char})] = 4
			}
			previous = char
		case unicode.IsLetter(char) || unicode.IsDigit(char):
			previous = 0
			word.WriteRune(unicode.ToLower(char))
		default:
			previous = 0
			flush()
		}
	}
	flush()
	return terms
}
