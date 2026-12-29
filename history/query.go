// Package history answers transaction searches from the PostgreSQL database
// CometBFT's psql event sink fills (aetherd with [tx_index] indexer = "psql").
// That sink answers no searches itself, so historyd serves the two calls our
// services make, cosmos.tx.v1beta1.Service/GetTxsEvent and GetTx, with the
// same answers a kv-indexed node gives, without loading every match.
// See docs/HISTORY-INDEXER.md.
package history

import (
	_ "embed"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cometbft/cometbft/libs/pubsub/query/syntax"
	cmttypes "github.com/cometbft/cometbft/types"
)

// Schema is the database schema historyd expects (`historyd schema`).
//
//go:embed schema.sql
var Schema string

// DefaultContainsKeys are the attributes a CONTAINS search may name: the two
// with a trigram index in the schema. CONTAINS on anything else would scan
// every attribute, so it is refused.
var DefaultContainsKeys = []string{"escrow_created.terms", "escrow_bond_taken.seller"}

const (
	// MaxQueryBytes caps a query's length. The longest thing our services
	// send is a whole tx.signature (3,228 characters).
	MaxQueryBytes = 8 << 10
	// MaxConds caps the attribute conditions of one query. Each is a join;
	// a few hundred keep PostgreSQL's planner busy for the whole statement
	// timeout whatever the tables hold. Our services send one or two.
	MaxConds = 8
	// maxTerms caps every condition together (height bounds included).
	maxTerms = 16
)

// ErrQuery marks a query historyd refuses (answered InvalidArgument).
var ErrQuery = errors.New("history: query not supported")

// Cond is one attribute condition: composite key (type.key), and either an
// exact value or a substring.
type Cond struct {
	Key      string
	Value    string
	Contains bool
}

// Plan is a parsed search. The attribute conditions must all hold within one
// event of a transaction, as in CometBFT v0.38's kv index; the height and hash
// conditions apply to the transaction.
type Plan struct {
	MinHeight int64 // 0: no lower bound
	MaxHeight int64 // 0: no upper bound
	Hash      string
	Conds     []Cond
}

// Empty reports whether the plan can match nothing (an empty height range).
func (p Plan) Empty() bool {
	return p.MaxHeight > 0 && p.MinHeight > p.MaxHeight
}

// Parse turns a CometBFT event query into a Plan, refusing the forms historyd
// doesn't serve. It accepts what our services send: `=` on an attribute with a
// quoted value, CONTAINS on the allowed keys, tx.height with = < <= > >=, and
// tx.hash with =.
func Parse(q string, containsKeys map[string]bool) (Plan, error) {
	var p Plan
	if strings.TrimSpace(q) == "" {
		return p, fmt.Errorf("%w: query cannot be empty", ErrQuery)
	}
	if len(q) > MaxQueryBytes {
		return p, fmt.Errorf("%w: query is %d bytes; at most %d", ErrQuery, len(q), MaxQueryBytes)
	}
	// PostgreSQL stores neither a NUL byte nor broken UTF-8, so no stored
	// attribute can equal or contain such a value.
	if !utf8.ValidString(q) || strings.IndexByte(q, 0) >= 0 {
		return p, fmt.Errorf("%w: query must be valid UTF-8 without NUL bytes", ErrQuery)
	}
	ast, err := syntax.Parse(q)
	if err != nil {
		return p, fmt.Errorf("%w: %v", ErrQuery, err)
	}
	if len(ast) > maxTerms {
		return p, fmt.Errorf("%w: %d conditions; at most %d", ErrQuery, len(ast), maxTerms)
	}
	for _, c := range ast {
		switch c.Tag {
		case cmttypes.TxHeightKey:
			if err := p.height(c); err != nil {
				return p, err
			}
		case cmttypes.TxHashKey:
			if c.Op != syntax.TEq || c.Arg == nil || c.Arg.Type != syntax.TString {
				return p, fmt.Errorf("%w: tx.hash takes = and a quoted hash", ErrQuery)
			}
			h := strings.ToUpper(c.Arg.Value())
			if p.Hash != "" && p.Hash != h {
				p.MinHeight, p.MaxHeight = 2, 1 // two different hashes: nothing
			}
			p.Hash = h
		default:
			if c.Arg == nil || c.Arg.Type != syntax.TString {
				return p, fmt.Errorf("%w: %s needs a quoted value", ErrQuery, c.Tag)
			}
			switch c.Op {
			case syntax.TEq:
				p.Conds = append(p.Conds, Cond{Key: c.Tag, Value: c.Arg.Value()})
			case syntax.TContains:
				if !containsKeys[c.Tag] {
					return p, fmt.Errorf("%w: CONTAINS is served only on %s", ErrQuery, strings.Join(DefaultContainsKeys, ", "))
				}
				p.Conds = append(p.Conds, Cond{Key: c.Tag, Value: c.Arg.Value(), Contains: true})
			default:
				return p, fmt.Errorf("%w: %s supports = and CONTAINS only", ErrQuery, c.Tag)
			}
		}
	}
	if len(p.Conds) > MaxConds {
		return p, fmt.Errorf("%w: %d attribute conditions; at most %d", ErrQuery, len(p.Conds), MaxConds)
	}
	return p, nil
}

func (p *Plan) height(c syntax.Condition) error {
	if c.Arg == nil || (c.Arg.Type != syntax.TNumber && c.Arg.Type != syntax.TString) {
		return fmt.Errorf("%w: tx.height needs a number", ErrQuery)
	}
	var v int64
	if c.Arg.Type == syntax.TString {
		n, err := strconv.ParseInt(c.Arg.Value(), 10, 64)
		if err != nil || n < 0 || n > math.MaxInt64/2 {
			return fmt.Errorf("%w: tx.height needs a number", ErrQuery)
		}
		v = n
	} else {
		num := c.Arg.Number()
		if num == nil {
			return fmt.Errorf("%w: tx.height needs a number", ErrQuery)
		}
		f, _ := num.Float64()
		if f != math.Trunc(f) || f < 0 || f > math.MaxInt64/2 {
			return fmt.Errorf("%w: tx.height needs a whole number", ErrQuery)
		}
		v = int64(f)
	}
	lo, hi := int64(0), int64(0)
	switch c.Op {
	case syntax.TEq:
		lo, hi = v, v
	case syntax.TGeq:
		lo = v
	case syntax.TGt:
		lo = v + 1
	case syntax.TLeq:
		hi = v
	case syntax.TLt:
		hi = v - 1
	default:
		return fmt.Errorf("%w: tx.height supports = < <= > >=", ErrQuery)
	}
	if lo > p.MinHeight {
		p.MinHeight = lo
	}
	if c.Op == syntax.TLt || c.Op == syntax.TLeq || c.Op == syntax.TEq {
		if hi < 1 {
			p.MinHeight, p.MaxHeight = 2, 1 // nothing is below height 1
			return nil
		}
		if p.MaxHeight == 0 || hi < p.MaxHeight {
			p.MaxHeight = hi
		}
	}
	return nil
}

// likePattern escapes s for a LIKE '%s%' match (backslash is Postgres's
// default LIKE escape).
func likePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

// sqlFor builds the search: newest or oldest first by (height, index), as
// CometBFT's tx_search sorts, limit+1 rows from offset (the extra row says
// whether more follow). The attribute conditions select transaction row IDs,
// so a busy address costs its matches as integers, not as results.
func sqlFor(p Plan, chainID string, desc bool, limit, offset int) (string, []any) {
	args := []any{chainID}
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	var b strings.Builder
	b.WriteString(`SELECT b.height, t.index, t.tx_result FROM tx_results t JOIN blocks b ON b.rowid = t.block_id WHERE b.chain_id = $1`)
	if p.MinHeight > 0 {
		b.WriteString(" AND b.height >= " + arg(p.MinHeight))
	}
	if p.MaxHeight > 0 {
		b.WriteString(" AND b.height <= " + arg(p.MaxHeight))
	}
	if p.Hash != "" {
		b.WriteString(" AND t.tx_hash = " + arg(p.Hash))
	}
	if len(p.Conds) > 0 {
		// Every attribute condition must hold within one event, as in
		// CometBFT v0.38's kv index (it intersects matches by transaction hash
		// and event sequence), so "a.x='1' AND b.y='2'" matches nothing.
		b.WriteString(" AND t.rowid IN (SELECT e.tx_id FROM events e")
		for i, c := range p.Conds {
			a := "a" + strconv.Itoa(i)
			b.WriteString(" JOIN attributes " + a + " ON " + a + ".event_id = e.rowid AND " + a + ".composite_key = " + arg(c.Key))
			if c.Contains {
				b.WriteString(" AND " + a + ".value LIKE " + arg(likePattern(c.Value)))
			} else {
				v := arg(c.Value)
				// The prefix matches the index (schema.sql: attr_key_value).
				b.WriteString(" AND left(" + a + ".value, 256) = left(" + v + ", 256) AND " + a + ".value = " + v)
			}
		}
		b.WriteString(" WHERE e.tx_id IS NOT NULL)")
	}
	if desc {
		b.WriteString(" ORDER BY b.height DESC, t.index DESC")
	} else {
		b.WriteString(" ORDER BY b.height ASC, t.index ASC")
	}
	b.WriteString(" LIMIT " + arg(limit+1) + " OFFSET " + arg(offset))
	return b.String(), args
}
