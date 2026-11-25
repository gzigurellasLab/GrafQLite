package cypher

import "fmt"

func registerTransactionBuiltinsLocked() {
	storeUnlocked(&Procedure{
		Name:          "tx.getMetaData",
		Description:   "Provides attached transaction metadata.",
		Outs:          []ProcOut{{Name: "metadata", Type: "MAP", Description: "Metadata about the transaction."}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			if err := tx.CheckCancelled(); err != nil {
				return nil, err
			}
			return [][]any{{tx.TransactionMetadata()}}, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:        "tx.setMetaData",
		Description: "Attaches a map of data to the transaction. The data will be printed when listing queries, and inserted into the query log.",
		Args:        []ProcParam{{Name: "data", Type: "MAP", Description: "Metadata to attach to the transaction."}},
		Mode:        TxReadOnly,
		DisplayMode: "DBMS",
		BuiltIn:     true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			if len(args) != 1 {
				return nil, fmt.Errorf("tx.setMetaData: expected one map argument")
			}
			metadata, ok := args[0].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("tx.setMetaData: data must be a map")
			}
			if err := tx.CheckCancelled(); err != nil {
				return nil, err
			}
			tx.SetTransactionMetadata(metadata)
			return nil, nil
		},
	})
}
