package adguard

import (
	"context"
	"errors"
	"slices"
	"strings"
)

const (
	// BlockBegin marca el inicio del bloque administrado por Parental Guard en user_rules.
	BlockBegin = "! parental-guard:begin"
	// BlockEnd marca el fin del bloque administrado por Parental Guard en user_rules.
	BlockEnd = "! parental-guard:end"
)

// ErrBlockCorrupt indica que los marcadores de Parental Guard en user_rules están incompletos,
// duplicados o en desorden, o que el bloque propuesto contiene marcadores o saltos de línea.
var ErrBlockCorrupt = errors.New("adguard: bloque de parental-guard corrupto en user_rules")

// MergeBlock reemplaza únicamente el bloque delimitado por BlockBegin y BlockEnd dentro de
// userRules, manteniendo intactas y en su orden original las demás líneas. Nunca muta userRules.
func MergeBlock(userRules, block []string) ([]string, bool, error) {
	for _, line := range block {
		if strings.ContainsAny(line, "\r\n") {
			return nil, false, ErrBlockCorrupt
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == BlockBegin || trimmed == BlockEnd {
			return nil, false, ErrBlockCorrupt
		}
	}

	var begins, ends []int
	for i, line := range userRules {
		switch strings.TrimSpace(line) {
		case BlockBegin:
			begins = append(begins, i)
		case BlockEnd:
			ends = append(ends, i)
		}
	}

	if len(begins) == 0 && len(ends) == 0 {
		if len(block) == 0 {
			return slices.Clone(userRules), false, nil
		}
		merged := make([]string, 0, len(userRules)+len(block)+2)
		merged = append(merged, userRules...)
		merged = append(merged, BlockBegin)
		merged = append(merged, block...)
		merged = append(merged, BlockEnd)
		return merged, true, nil
	}

	if len(begins) != 1 || len(ends) != 1 || begins[0] > ends[0] {
		return nil, false, ErrBlockCorrupt
	}

	b, e := begins[0], ends[0]
	before := userRules[:b]
	after := userRules[e+1:]

	if len(block) == 0 {
		merged := make([]string, 0, len(before)+len(after))
		merged = append(merged, before...)
		merged = append(merged, after...)
		return merged, true, nil
	}

	merged := make([]string, 0, len(before)+len(block)+2+len(after))
	merged = append(merged, before...)
	merged = append(merged, BlockBegin)
	merged = append(merged, block...)
	merged = append(merged, BlockEnd)
	merged = append(merged, after...)

	return merged, !slices.Equal(userRules, merged), nil
}

// SyncBlock lee las reglas actuales con FilteringStatus, fusiona únicamente el bloque de
// Parental Guard y llama a SetRules solo si hubo cambios. Devuelve true si escribió en AdGuard.
func (c *Client) SyncBlock(ctx context.Context, block []string) (bool, error) {
	status, err := c.FilteringStatus(ctx)
	if err != nil {
		return false, err
	}
	merged, changed, err := MergeBlock(status.UserRules, block)
	if err != nil || !changed {
		return false, err
	}
	if err := c.SetRules(ctx, merged); err != nil {
		return false, err
	}
	return true, nil
}
