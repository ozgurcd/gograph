package precise

import "go/types"

// typeSubstitution maps type parameters to type arguments.
type typeSubstitution map[*types.TypeParam]types.Type

// eachType calls visit with value and the types written in it. It does not
// enter the declaration of a named type, only its type arguments.
func eachType(value types.Type, visit func(types.Type)) {
	each := func(tuple *types.Tuple) {
		for index := range tuple.Len() {
			eachType(tuple.At(index).Type(), visit)
		}
	}
	value = types.Unalias(value)
	visit(value)
	switch typed := value.(type) {
	case *types.Named:
		for index := range typed.TypeArgs().Len() {
			eachType(typed.TypeArgs().At(index), visit)
		}
	case *types.Pointer:
		eachType(typed.Elem(), visit)
	case *types.Slice:
		eachType(typed.Elem(), visit)
	case *types.Array:
		eachType(typed.Elem(), visit)
	case *types.Chan:
		eachType(typed.Elem(), visit)
	case *types.Map:
		eachType(typed.Key(), visit)
		eachType(typed.Elem(), visit)
	case *types.Signature:
		each(typed.Params())
		each(typed.Results())
	case *types.Struct:
		for index := range typed.NumFields() {
			eachType(typed.Field(index).Type(), visit)
		}
	case *types.Interface:
		for index := range typed.NumExplicitMethods() {
			eachType(typed.ExplicitMethod(index).Type(), visit)
		}
		for index := range typed.NumEmbeddeds() {
			eachType(typed.EmbeddedType(index), visit)
		}
	case *types.Union:
		for index := range typed.Len() {
			eachType(typed.Term(index).Type(), visit)
		}
	}
}

// freeParameters lists the type parameters used in values.
func freeParameters(values ...types.Type) []*types.TypeParam {
	var parameters []*types.TypeParam
	seen := map[*types.TypeParam]bool{}
	for _, value := range values {
		eachType(value, func(part types.Type) {
			if parameter, ok := part.(*types.TypeParam); ok && !seen[parameter] {
				seen[parameter] = true
				parameters = append(parameters, parameter)
			}
		})
	}
	return parameters
}

// typeNesting is how deep instantiated types are nested in value.
func typeNesting(value types.Type) int {
	named, ok := types.Unalias(value).(*types.Named)
	if !ok {
		deepest := 0
		eachType(value, func(part types.Type) {
			if inner, ok := part.(*types.Named); ok && inner.TypeArgs().Len() > 0 {
				deepest = max(deepest, typeNesting(inner))
			}
		})
		return deepest
	}
	deepest := 0
	for index := range named.TypeArgs().Len() {
		deepest = max(deepest, 1+typeNesting(named.TypeArgs().At(index)))
	}
	return deepest
}

// replaced is value with its type parameters replaced. A type without any is
// returned as it is.
func (calls *genericCalls) replaced(value types.Type, replace typeSubstitution) types.Type {
	if len(freeParameters(value)) == 0 {
		return value
	}
	inner := func(part types.Type) types.Type { return calls.replaced(part, replace) }
	variables := func(tuple *types.Tuple) *types.Tuple {
		result := make([]*types.Var, tuple.Len())
		for index := range result {
			variable := tuple.At(index)
			result[index] = types.NewParam(variable.Pos(), variable.Pkg(), variable.Name(), inner(variable.Type()))
		}
		return types.NewTuple(result...)
	}
	switch typed := types.Unalias(value).(type) {
	case *types.TypeParam:
		if argument := replace[typed]; argument != nil {
			return argument
		}
	case *types.Named:
		arguments := make([]types.Type, typed.TypeArgs().Len())
		for index := range arguments {
			arguments[index] = inner(typed.TypeArgs().At(index))
		}
		if instance, err := types.Instantiate(calls.context, typed.Origin(), arguments, false); err == nil {
			return instance
		}
	case *types.Pointer:
		return types.NewPointer(inner(typed.Elem()))
	case *types.Slice:
		return types.NewSlice(inner(typed.Elem()))
	case *types.Array:
		return types.NewArray(inner(typed.Elem()), typed.Len())
	case *types.Chan:
		return types.NewChan(typed.Dir(), inner(typed.Elem()))
	case *types.Map:
		return types.NewMap(inner(typed.Key()), inner(typed.Elem()))
	case *types.Signature:
		return types.NewSignatureType(nil, nil, nil, variables(typed.Params()), variables(typed.Results()), typed.Variadic())
	case *types.Struct:
		fields, tags := make([]*types.Var, typed.NumFields()), make([]string, typed.NumFields())
		for index := range fields {
			field := typed.Field(index)
			fields[index] = types.NewField(field.Pos(), field.Pkg(), field.Name(), inner(field.Type()), field.Embedded())
			tags[index] = typed.Tag(index)
		}
		return types.NewStruct(fields, tags)
	case *types.Interface:
		methods, embedded := make([]*types.Func, typed.NumExplicitMethods()), make([]types.Type, typed.NumEmbeddeds())
		for index := range methods {
			method := typed.ExplicitMethod(index)
			signature, ok := inner(method.Type()).(*types.Signature)
			if !ok {
				return value
			}
			methods[index] = types.NewFunc(method.Pos(), method.Pkg(), method.Name(), signature)
		}
		for index := range embedded {
			embedded[index] = inner(typed.EmbeddedType(index))
		}
		return types.NewInterfaceType(methods, embedded).Complete()
	case *types.Union:
		terms := make([]*types.Term, typed.Len())
		for index := range terms {
			terms[index] = types.NewTerm(typed.Term(index).Tilde(), inner(typed.Term(index).Type()))
		}
		return types.NewUnion(terms)
	}
	return value
}
