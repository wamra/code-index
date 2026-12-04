package main

import (
	"fmt"
	"strings"
)

// unifiedDiff returns a unified diff (three lines of context) of the lines of
// a and b, or "" when they are equal. Config files are small, so a plain
// longest-common-subsequence table is enough.
func unifiedDiff(nameA, nameB, a, b string) string {
	if a == b {
		return ""
	}
	la, lb := splitLines(a), splitLines(b)
	n, m := len(la), len(lb)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if la[i] == lb[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	type op struct {
		tag  byte // ' ', '-', '+'
		text string
	}
	var ops []op
	for i, j := 0, 0; i < n || j < m; {
		switch {
		case i < n && j < m && la[i] == lb[j]:
			ops = append(ops, op{' ', la[i]})
			i++
			j++
		case i < n && (j == m || lcs[i+1][j] >= lcs[i][j+1]):
			ops = append(ops, op{'-', la[i]})
			i++
		default:
			ops = append(ops, op{'+', lb[j]})
			j++
		}
	}
	const ctx = 3
	var sb strings.Builder
	fmt.Fprintf(&sb, "--- %s\n+++ %s\n", nameA, nameB)
	// line numbers (1-based) of the first line of each op in a and b
	aLine, bLine := make([]int, len(ops)+1), make([]int, len(ops)+1)
	aLine[0], bLine[0] = 1, 1
	for k, o := range ops {
		aLine[k+1], bLine[k+1] = aLine[k], bLine[k]
		if o.tag != '+' {
			aLine[k+1]++
		}
		if o.tag != '-' {
			bLine[k+1]++
		}
	}
	for k := 0; k < len(ops); {
		if ops[k].tag == ' ' {
			k++
			continue
		}
		start := max(k-ctx, 0)
		end := k
		// extend the hunk while another change is within 2*ctx lines
		for last := k; ; {
			for end < len(ops) && ops[end].tag != ' ' {
				last = end
				end++
			}
			next := end
			for next < len(ops) && ops[next].tag == ' ' {
				next++
			}
			if next < len(ops) && next-last-1 <= 2*ctx {
				end = next
				continue
			}
			end = min(last+1+ctx, len(ops))
			break
		}
		ca, cb := 0, 0
		for _, o := range ops[start:end] {
			if o.tag != '+' {
				ca++
			}
			if o.tag != '-' {
				cb++
			}
		}
		fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@\n", aLine[start], ca, bLine[start], cb)
		for _, o := range ops[start:end] {
			sb.WriteByte(o.tag)
			sb.WriteString(o.text)
			sb.WriteByte('\n')
		}
		k = end
	}
	return sb.String()
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}
