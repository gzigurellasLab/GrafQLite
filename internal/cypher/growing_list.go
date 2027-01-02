package cypher

import (
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
)

// growingList is the last list that got more elements. If it is the one that
// gets the next ones too, as in reduce(l = [], x IN xs | l + x), it has space
// for more, and does not need to be copied each time. A list never changes: the
// longer one only shares the elements of the shorter one.
type growingList []any

// add returns the list with more elements at its end.
func (g *growingList) add(list []any, added ...any) ([]any, error) {
	if len(list) == 0 || len(*g) != len(list) || &(*g)[0] != &list[0] {
		if err := memlimit.Reserve(16 * uint64(len(list)+len(added))); err != nil {
			return nil, err
		}
		*g = append(make([]any, 0, len(list)+len(added)), list...)
	}
	if cap(*g)-len(*g) < len(added) {
		if err := memlimit.Reserve(32 * uint64(len(list)+len(added))); err != nil {
			return nil, err
		}
	}
	*g = append(*g, added...)
	return slices.Clip(*g), nil
}
