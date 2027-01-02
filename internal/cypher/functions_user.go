package cypher

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

type userFunction struct {
	info            FunctionInfo
	minArgs         int
	maxArgs         int // -1 means unbounded
	call            func([]any) (any, error)
	callWithContext func(UserFunctionContext, []any) (any, error)
}

// UserFunctionContext exposes only property reads on entities explicitly
// passed to a contextual user function. It does not expose the graph or a
// transaction handle. In authenticated execution, reads are filtered by the
// caller's privileges unless the server authorized boosted execution.
type UserFunctionContext struct {
	eval    *EvalCtx
	boosted bool
}

// ProcedureContext provides the same constrained entity-property access as a
// contextual user function, without exposing a transaction or graph handle.
type ProcedureContext struct {
	userFunctionContext UserFunctionContext
}

// IsBoosted reports whether this procedure call was authorized for boosted
// execution by the authenticated adapter.
func (c ProcedureContext) IsBoosted() bool { return c.userFunctionContext.IsBoosted() }

// Property reads a visible property from an entity supplied as a procedure
// argument. The result follows the same nil/false behavior as UDF contexts.
func (c ProcedureContext) Property(entity any, property string) (any, bool, error) {
	return c.userFunctionContext.Property(entity, property)
}

// Properties returns a copy of the visible properties on a supplied entity.
func (c ProcedureContext) Properties(entity any) (map[string]any, error) {
	return c.userFunctionContext.Properties(entity)
}

// UserFunctionEntity is an opaque graph entity passed to a contextual user
// function. Its underlying node or relationship is intentionally inaccessible;
// property reads must go through UserFunctionContext so visibility rules apply.
type UserFunctionEntity struct {
	entity any
}

// IsBoosted reports whether the caller has both EXECUTE and EXECUTE BOOSTED
// privileges for this function. Embedded callers always receive false.
func (c UserFunctionContext) IsBoosted() bool { return c.boosted }

// Property reads a property from a node or relationship passed as an
// argument. Missing entities/properties return (nil, false, nil).
func (c UserFunctionContext) Property(entity any, property string) (any, bool, error) {
	wrapped, ok := entity.(UserFunctionEntity)
	if !ok {
		return nil, false, nil
	}
	props, ok := graphEntityProperties(wrapped.entity)
	if !ok {
		return nil, false, nil
	}
	if !c.boosted {
		visible, err := propertyVisible(c.eval, wrapped.entity, property)
		if err != nil || !visible {
			return nil, false, err
		}
	}
	value, exists := props[property]
	return value, exists, nil
}

// Properties returns a copy of the visible properties on a node or
// relationship passed as an argument. The copy cannot mutate graph state.
func (c UserFunctionContext) Properties(entity any) (map[string]any, error) {
	wrapped, ok := entity.(UserFunctionEntity)
	if !ok {
		return nil, nil
	}
	props, ok := graphEntityProperties(wrapped.entity)
	if !ok {
		return nil, nil
	}
	if !c.boosted {
		return visibleEntityProperties(c.eval, wrapped.entity)
	}
	copy := make(map[string]any, len(props))
	for key, value := range props {
		copy[key] = cloneUserFunctionValue(value)
	}
	return copy, nil
}

func wrapContextualUserFunctionValue(value any) any {
	switch typed := value.(type) {
	case *graph.Node, *graph.Relationship:
		return UserFunctionEntity{entity: typed}
	case []any:
		copy := make([]any, len(typed))
		for index, item := range typed {
			copy[index] = wrapContextualUserFunctionValue(item)
		}
		return copy
	case map[string]any:
		copy := make(map[string]any, len(typed))
		for key, item := range typed {
			copy[key] = wrapContextualUserFunctionValue(item)
		}
		return copy
	case PathValue:
		copy := make(PathValue, len(typed))
		for index, item := range typed {
			copy[index] = wrapContextualUserFunctionValue(item)
		}
		return copy
	default:
		return value
	}
}

// sanitizeLegacyUserFunctionValue preserves the legacy Go entity types while
// severing their reference to the live graph and applying the same property
// filter used by Cypher property access. Legacy callbacks have no context API,
// so passing raw matched entities would let them bypass property privileges by
// reading Node.Props or Relationship.Props directly.
func sanitizeLegacyUserFunctionValue(ctx *EvalCtx, value any, boosted bool) (any, error) {
	switch typed := value.(type) {
	case *graph.Node:
		if typed == nil {
			return (*graph.Node)(nil), nil
		}
		copy := &graph.Node{ID: typed.ID, Source: typed.Source, Labels: append([]string(nil), typed.Labels...), Deleted: typed.Deleted, Props: graph.Properties{}}
		for key, property := range typed.Props {
			if !boosted {
				visible, err := propertyVisible(ctx, typed, key)
				if err != nil {
					return nil, err
				}
				if !visible {
					continue
				}
			}
			copy.Props[key] = cloneUserFunctionValue(property)
		}
		return copy, nil
	case *graph.Relationship:
		if typed == nil {
			return (*graph.Relationship)(nil), nil
		}
		copy := &graph.Relationship{
			ID: typed.ID, Type: typed.Type, Start: typed.Start, End: typed.End,
			Deleted: typed.Deleted, Props: graph.Properties{},
		}
		for key, property := range typed.Props {
			if !boosted {
				visible, err := propertyVisible(ctx, typed, key)
				if err != nil {
					return nil, err
				}
				if !visible {
					continue
				}
			}
			copy.Props[key] = cloneUserFunctionValue(property)
		}
		if typed.VirtualStart != nil {
			start, err := sanitizeLegacyUserFunctionValue(ctx, typed.VirtualStart, boosted)
			if err != nil {
				return nil, err
			}
			copy.VirtualStart = start.(*graph.Node)
		}
		if typed.VirtualEnd != nil {
			end, err := sanitizeLegacyUserFunctionValue(ctx, typed.VirtualEnd, boosted)
			if err != nil {
				return nil, err
			}
			copy.VirtualEnd = end.(*graph.Node)
		}
		return copy, nil
	case []any:
		copy := make([]any, len(typed))
		for index, item := range typed {
			sanitized, err := sanitizeLegacyUserFunctionValue(ctx, item, boosted)
			if err != nil {
				return nil, err
			}
			copy[index] = sanitized
		}
		return copy, nil
	case map[string]any:
		copy := make(map[string]any, len(typed))
		for key, item := range typed {
			sanitized, err := sanitizeLegacyUserFunctionValue(ctx, item, boosted)
			if err != nil {
				return nil, err
			}
			copy[key] = sanitized
		}
		return copy, nil
	case PathValue:
		copy := make(PathValue, len(typed))
		for index, item := range typed {
			sanitized, err := sanitizeLegacyUserFunctionValue(ctx, item, boosted)
			if err != nil {
				return nil, err
			}
			copy[index] = sanitized
		}
		return copy, nil
	default:
		return value, nil
	}
}

func cloneUserFunctionValue(value any) any {
	switch typed := value.(type) {
	case []any:
		copy := make([]any, len(typed))
		for index, item := range typed {
			copy[index] = cloneUserFunctionValue(item)
		}
		return copy
	case map[string]any:
		copy := make(map[string]any, len(typed))
		for key, item := range typed {
			copy[key] = cloneUserFunctionValue(item)
		}
		return copy
	default:
		return value
	}
}

func userFunctionBoosted(ctx *EvalCtx, name string) bool {
	if ctx == nil {
		return false
	}
	boosts, ok := ctx.params[UserFunctionBoostsParam].(map[string]bool)
	return ok && boosts[strings.ToLower(name)]
}

// UserFunctionBoostsParam is reserved for authenticated adapters. Its value
// is a map from lower-case function names to per-call boost decisions.
const UserFunctionBoostsParam = "__gql.userFunctionBoosts"

// ProcedureBoostsParam is reserved for authenticated adapters. Its value is a
// map from lower-case procedure names to per-call boost decisions.
const ProcedureBoostsParam = "__gql.procedureBoosts"

type userAggregateFunction struct {
	info    FunctionInfo
	minArgs int
	maxArgs int // -1 means unbounded
	initial func() any
	step    func(any, []any) (any, error)
	result  func(any) (any, error)
}

var (
	userFunctionsMu sync.RWMutex
	userFunctions   = map[string]userFunction{}
	userAggregates  = map[string]userAggregateFunction{}
	functionNameRE  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)*$`)
)

// RegisterUserFunction adds a process-local scalar function to Cypher. Names
// are case-insensitive and may be namespaced with dots. Built-in names cannot
// be replaced. A negative maxArgs permits any arity at or above minArgs.
func RegisterUserFunction(name, description, signature, returnDescription string, minArgs, maxArgs int, rolesExecution []string, call func([]any) (any, error)) error {
	return RegisterUserFunctionWithRoles(name, description, signature, returnDescription, minArgs, maxArgs, rolesExecution, nil, call)
}

// RegisterUserFunctionWithRoles registers a process-local function and its
// execution/boosted-execution role metadata for SHOW FUNCTIONS. Boosted role
// metadata is descriptive. For filtered property reads during authenticated
// boosted execution, use RegisterContextualUserFunction; the legacy callback
// receives evaluated values and has no security-aware graph access context.
func RegisterUserFunctionWithRoles(name, description, signature, returnDescription string, minArgs, maxArgs int, rolesExecution, rolesBoostedExecution []string, call func([]any) (any, error)) error {
	return registerUserFunction(name, description, signature, returnDescription, minArgs, maxArgs, rolesExecution, rolesBoostedExecution, call, nil)
}

// RegisterContextualUserFunction registers a scalar UDF that can inspect the
// properties of graph entities passed to it. The context intentionally omits
// graph-wide access and mutation APIs.
func RegisterContextualUserFunction(name, description, signature, returnDescription string, minArgs, maxArgs int, rolesExecution, rolesBoostedExecution []string, call func(UserFunctionContext, []any) (any, error)) error {
	if call == nil {
		return fmt.Errorf("cypher: function %q has no implementation", name)
	}
	return registerUserFunction(name, description, signature, returnDescription, minArgs, maxArgs, rolesExecution, rolesBoostedExecution, nil, call)
}

func registerUserFunction(name, description, signature, returnDescription string, minArgs, maxArgs int, rolesExecution, rolesBoostedExecution []string, call func([]any) (any, error), callWithContext func(UserFunctionContext, []any) (any, error)) error {
	name = strings.TrimSpace(name)
	if !functionNameRE.MatchString(name) {
		return fmt.Errorf("cypher: invalid user function name %q", name)
	}
	key := strings.ToLower(name)
	if builtinFunctionName(key) {
		return fmt.Errorf("cypher: cannot replace built-in function %q", name)
	}
	if minArgs < 0 || maxArgs >= 0 && maxArgs < minArgs {
		return fmt.Errorf("cypher: invalid argument range for function %q", name)
	}
	if call == nil && callWithContext == nil {
		return fmt.Errorf("cypher: function %q has no implementation", name)
	}
	if strings.TrimSpace(signature) == "" {
		signature = fmt.Sprintf("%s(%d arguments) :: %s", name, minArgs, defaultFunctionReturn(returnDescription))
	}
	if strings.TrimSpace(description) == "" {
		description = "User-defined scalar function."
	}
	info := FunctionInfo{
		Name: name, Category: "user-defined", Description: description,
		Signature: signature, IsBuiltIn: false,
		ArgumentDescription: []any{}, ReturnDescription: defaultFunctionReturn(returnDescription),
		RolesExecution:        append([]string(nil), rolesExecution...),
		RolesBoostedExecution: append([]string(nil), rolesBoostedExecution...),
	}
	userFunctionsMu.Lock()
	defer userFunctionsMu.Unlock()
	if _, exists := userFunctions[key]; exists {
		return fmt.Errorf("cypher: function %q is already registered", name)
	}
	if _, exists := userAggregates[key]; exists {
		return fmt.Errorf("cypher: function %q is already registered", name)
	}
	userFunctions[key] = userFunction{info: info, minArgs: minArgs, maxArgs: maxArgs, call: call, callWithContext: callWithContext}
	return nil
}

// RegisterUserAggregateFunction registers a process-local aggregating UDF.
// The initializer creates one state per group; step receives that state and
// the evaluated arguments for one input row; result converts the final state
// to the projected value. Names share the scalar UDF namespace.
func RegisterUserAggregateFunction(name, description, signature, returnDescription string, minArgs, maxArgs int, rolesExecution, rolesBoostedExecution []string, initial func() any, step func(any, []any) (any, error), result func(any) (any, error)) error {
	name = strings.TrimSpace(name)
	if !functionNameRE.MatchString(name) {
		return fmt.Errorf("cypher: invalid user aggregate function name %q", name)
	}
	key := strings.ToLower(name)
	if builtinFunctionName(key) {
		return fmt.Errorf("cypher: cannot replace built-in function %q", name)
	}
	if minArgs < 0 || maxArgs >= 0 && maxArgs < minArgs {
		return fmt.Errorf("cypher: invalid argument range for function %q", name)
	}
	if initial == nil || step == nil || result == nil {
		return fmt.Errorf("cypher: aggregate function %q requires initializer, step, and result callbacks", name)
	}
	if strings.TrimSpace(signature) == "" {
		signature = fmt.Sprintf("%s(%d arguments) :: %s", name, minArgs, defaultFunctionReturn(returnDescription))
	}
	if strings.TrimSpace(description) == "" {
		description = "User-defined aggregating function."
	}
	info := FunctionInfo{
		Name: name, Category: "user-defined", Description: description,
		Signature: signature, IsBuiltIn: false, Aggregating: true,
		ArgumentDescription: []any{}, ReturnDescription: defaultFunctionReturn(returnDescription),
		RolesExecution:        append([]string(nil), rolesExecution...),
		RolesBoostedExecution: append([]string(nil), rolesBoostedExecution...),
	}
	userFunctionsMu.Lock()
	defer userFunctionsMu.Unlock()
	if _, exists := userFunctions[key]; exists {
		return fmt.Errorf("cypher: function %q is already registered", name)
	}
	if _, exists := userAggregates[key]; exists {
		return fmt.Errorf("cypher: function %q is already registered", name)
	}
	userAggregates[key] = userAggregateFunction{info: info, minArgs: minArgs, maxArgs: maxArgs, initial: initial, step: step, result: result}
	return nil
}

// UnregisterUserFunction removes a process-local user-defined function.
func UnregisterUserFunction(name string) bool {
	userFunctionsMu.Lock()
	defer userFunctionsMu.Unlock()
	key := strings.ToLower(strings.TrimSpace(name))
	if _, exists := userFunctions[key]; !exists {
		return false
	}
	delete(userFunctions, key)
	return true
}

// UnregisterUserAggregateFunction removes a process-local aggregating UDF.
func UnregisterUserAggregateFunction(name string) bool {
	userFunctionsMu.Lock()
	defer userFunctionsMu.Unlock()
	key := strings.ToLower(strings.TrimSpace(name))
	if _, exists := userAggregates[key]; !exists {
		return false
	}
	delete(userAggregates, key)
	return true
}

func lookupUserFunction(name string) (userFunction, bool) {
	userFunctionsMu.RLock()
	defer userFunctionsMu.RUnlock()
	function, exists := userFunctions[strings.ToLower(name)]
	return function, exists
}

// UserFunctionExecutionRoles returns the roles that a function is restricted
// to, and those that can run it with elevated privileges. Nil means all.
func UserFunctionExecutionRoles(name string) (execution, boosted []string) {
	if function, found := lookupUserFunction(name); found {
		return function.info.RolesExecution, function.info.RolesBoostedExecution
	}
	function, _ := lookupUserAggregateFunction(name)
	return function.info.RolesExecution, function.info.RolesBoostedExecution
}

func lookupUserAggregateFunction(name string) (userAggregateFunction, bool) {
	userFunctionsMu.RLock()
	defer userFunctionsMu.RUnlock()
	function, exists := userAggregates[strings.ToLower(name)]
	return function, exists
}

func isAggregateFunction(name string) bool {
	if aggFunctions[strings.ToLower(name)] {
		return true
	}
	_, exists := lookupUserAggregateFunction(name)
	return exists
}

// UserDefinedFunctionsCalled returns each registered user-defined function
// referenced by a Cypher source string. The lexer excludes strings/comments,
// allowing Bolt authorization to inspect nested expression calls without
// relying on a query-prefix regular expression.
func UserDefinedFunctionsCalled(source string) ([]FunctionInfo, error) {
	source, err := DecodeUnicodeEscapes(source)
	if err != nil {
		return nil, err
	}
	tokens, err := lex(source)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var functions []FunctionInfo
	for index := 0; index < len(tokens); index++ {
		if !isFunctionIdentifier(tokens[index]) {
			continue
		}
		start := index
		name := tokens[index].text
		for index+2 < len(tokens) && tokens[index+1].kind == tDot && isFunctionIdentifier(tokens[index+2]) {
			name += "." + tokens[index+2].text
			index += 2
		}
		if index+1 >= len(tokens) || tokens[index+1].kind != tLParen ||
			start > 0 && tokens[start-1].kind == tDot ||
			start > 0 && tokens[start-1].kind == tKeyword && strings.EqualFold(tokens[start-1].text, "call") {
			continue
		}
		functionInfo, exists := lookupUserFunction(name)
		var info FunctionInfo
		if exists {
			info = functionInfo.info
		} else if aggregate, ok := lookupUserAggregateFunction(name); ok {
			info, exists = aggregate.info, true
		}
		key := strings.ToLower(name)
		if exists && !seen[key] {
			seen[key] = true
			functions = append(functions, cloneFunctionInfo(info))
		}
	}
	sort.Slice(functions, func(i, j int) bool { return strings.ToLower(functions[i].Name) < strings.ToLower(functions[j].Name) })
	return functions, nil
}

func isFunctionIdentifier(value token) bool {
	return value.kind == tIdent || value.kind == tKeyword
}

func builtinFunctionName(name string) bool {
	if aggFunctions[name] || scalarFns[name] != nil || ctxFns[name] != nil {
		return true
	}
	switch name {
	case "all", "allreduce", "any", "none", "single", "timestamp", "date.truncate", "datetime.truncate", "localdatetime.truncate", "localtime.truncate", "time.truncate":
		return true
	default:
		return false
	}
}

func defaultFunctionReturn(value string) string {
	if strings.TrimSpace(value) == "" {
		return "ANY"
	}
	return strings.TrimSpace(value)
}

func userFunctionInfo() []FunctionInfo {
	userFunctionsMu.RLock()
	defer userFunctionsMu.RUnlock()
	functions := make([]FunctionInfo, 0, len(userFunctions)+len(userAggregates))
	for _, function := range userFunctions {
		functions = append(functions, cloneFunctionInfo(function.info))
	}
	for _, function := range userAggregates {
		functions = append(functions, cloneFunctionInfo(function.info))
	}
	sort.Slice(functions, func(i, j int) bool { return strings.ToLower(functions[i].Name) < strings.ToLower(functions[j].Name) })
	return functions
}

func cloneFunctionInfo(function FunctionInfo) FunctionInfo {
	function.ArgumentDescription = append([]any(nil), function.ArgumentDescription...)
	function.RolesExecution = append([]string(nil), function.RolesExecution...)
	function.RolesBoostedExecution = append([]string(nil), function.RolesBoostedExecution...)
	return function
}

func isKnownFunction(name string) bool {
	if knownFunctions[name] {
		return true
	}
	if _, exists := lookupUserFunction(name); exists {
		return true
	}
	_, exists := lookupUserAggregateFunction(name)
	return exists
}
