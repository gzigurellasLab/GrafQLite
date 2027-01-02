package cypher

import "fmt"

func registerCDCBuiltinsLocked() {
	current := &Procedure{
		Name:        "db.cdc.current",
		BuiltIn:     true,
		Description: "Returns the exclusive cursor for the latest committed transaction.",
		Outs: []ProcOut{
			{Name: "id", Type: "STRING", Description: "The change identifier."},
			{Name: "txCommitTime", Type: "ZONED DATETIME", Description: "The commit time of the last committed transaction.", inCypher25: true},
		},
		Fn: currentCDCResult,
	}
	storeUnlocked(current)
	storeUnlocked(&Procedure{
		Name:        "cdc.current",
		BuiltIn:     true,
		Description: current.Description,
		Outs:        []ProcOut{{Name: "id", Type: "STRING", Description: "The change identifier."}},
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			rows, err := currentCDCResult(tx, args)
			if err != nil {
				return nil, err
			}
			result := make([][]any, len(rows))
			for index, row := range rows {
				result[index] = []any{row[0]}
			}
			return result, nil
		},
	})
	earliest := &Procedure{
		Name:        "db.cdc.earliest",
		BuiltIn:     true,
		Description: "Returns the earliest available change cursor.",
		Outs:        []ProcOut{{Name: "id", Type: "STRING", Description: "The change identifier."}},
		Fn:          earliestCDCResult,
	}
	storeUnlocked(earliest)
	storeUnlocked(&Procedure{
		Name:        "cdc.earliest",
		BuiltIn:     true,
		Description: earliest.Description,
		Outs:        append([]ProcOut(nil), earliest.Outs...),
		Fn:          earliestCDCResult,
	})
	query := &Procedure{
		Name:        "db.cdc.query",
		BuiltIn:     true,
		Admin:       true,
		Description: "Returns captured graph changes after an exclusive change cursor.",
		Args: []ProcParam{
			{Name: "from", Type: "STRING", Optional: true, Default: "", HasDefault: true, Description: "The change identifier to query changes from."},
			{Name: "selectors", Type: "LIST<MAP>", Optional: true, Default: []any{}, HasDefault: true, Description: "An optional list of selectors to filter out changes."},
		},
		Outs: []ProcOut{
			{Name: "id", Type: "STRING", Description: "The change identifier for this change event. Used to continue querying from this change event."},
			{Name: "txId", Type: "INTEGER", Description: "A number identifying which transaction the change happened in, unique in combination with seq."},
			{Name: "seq", Type: "INTEGER", Description: "A number used for ordering changes that happened in the same transaction."},
			{Name: "metadata", Type: "MAP", Description: "Metadata from the transaction that caused this change event."},
			{Name: "event", Type: "MAP", Description: "The retrieved changes on the affected entity."},
		},
		Fn: queryCDCResult,
	}
	storeUnlocked(query)
	queryAlias := *query
	queryAlias.Name = "cdc.query"
	queryAlias.Args = append([]ProcParam(nil), query.Args...)
	queryAlias.Outs = append([]ProcOut(nil), query.Outs...)
	storeUnlocked(&queryAlias)
	storeUnlocked(&Procedure{
		Name:        "db.cdc.translateId",
		BuiltIn:     true,
		Admin:       true,
		Description: "Translate any provided change identifier to match the queried database.",
		Args:        []ProcParam{{Name: "from", Type: "STRING", Description: "The change identifier to translate."}},
		Outs:        []ProcOut{{Name: "id", Type: "STRING", Description: "The change identifier."}},
		Fn:          translateCDCIDResult,
	})
}

func currentCDCResult(tx *Tx, _ []any) ([][]any, error) {
	service, err := changeCaptureService(tx)
	if err != nil {
		return nil, err
	}
	id, err := service.CDCCurrentID()
	if err != nil {
		return nil, err
	}
	commitTime, available, err := service.CDCCurrentCommitTime()
	if err != nil {
		return nil, err
	}
	var value any
	if available {
		value = NewDateTimeValue(commitTime)
	}
	return [][]any{{id, value}}, nil
}

func earliestCDCResult(tx *Tx, _ []any) ([][]any, error) {
	service, err := changeCaptureService(tx)
	if err != nil {
		return nil, err
	}
	id, err := service.CDCEarliestID()
	if err != nil {
		return nil, err
	}
	return [][]any{{id}}, nil
}

func queryCDCResult(tx *Tx, args []any) ([][]any, error) {
	service, err := changeCaptureService(tx)
	if err != nil {
		return nil, err
	}
	from := ""
	var selectors []any
	if len(args) > 0 && args[0] != nil {
		value, ok := args[0].(string)
		if !ok {
			return nil, fmt.Errorf("db.cdc.query: from must be a STRING")
		}
		from = value
	}
	if len(args) > 1 && args[1] != nil {
		value, ok := args[1].([]any)
		if !ok {
			return nil, fmt.Errorf("db.cdc.query: selectors must be a LIST")
		}
		selectors = value
	}
	return service.CDCQuery(from, selectors)
}

func translateCDCIDResult(tx *Tx, args []any) ([][]any, error) {
	service, err := changeCaptureService(tx)
	if err != nil {
		return nil, err
	}
	if len(args) == 0 {
		return nil, fmt.Errorf("db.cdc.translateId: from must be a STRING")
	}
	from, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("db.cdc.translateId: from must be a STRING")
	}
	id, err := service.CDCTranslateID(from)
	if err != nil {
		return nil, err
	}
	return [][]any{{id}}, nil
}

func changeCaptureService(tx *Tx) (ChangeCaptureService, error) {
	value, ok := tx.ContextValue(ChangeCaptureServiceParam)
	if !ok {
		return nil, fmt.Errorf("change capture is unavailable in this execution context")
	}
	service, ok := value.(ChangeCaptureService)
	if !ok || service == nil {
		return nil, fmt.Errorf("change capture is unavailable in this execution context")
	}
	return service, nil
}
