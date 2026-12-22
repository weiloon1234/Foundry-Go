package rows

import (
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/internal/ormcore"
	"github.com/weiloon1234/Foundry-Go/value"
)

type outerRecord struct {
	ID       value.Nullable[int64]
	Nickname value.Nullable[string]
}
type outerFields struct {
	Row[outerRecord]
	ID       Field[outerRecord, value.Nullable[int64]]
	Nickname Field[outerRecord, value.Nullable[string]]
}

func outerSchema() outerFields {
	return Define(func(b Builder[outerRecord], r *outerRecord) outerFields {
		return outerFields{b.Row(), NullableNumberOf(b, &r.ID), NullableTextOf(b, &r.Nickname)}
	})
}

type correlationCount struct{ Count value.Nullable[int64] }
type correlationCountFields struct {
	Row[correlationCount]
	Count Field[correlationCount, value.Nullable[int64]]
}

func correlationCountSchema() correlationCountFields {
	return Define(func(b Builder[correlationCount], r *correlationCount) correlationCountFields {
		return correlationCountFields{b.Row(), NullableNumberOf(b, &r.Count)}
	})
}

type expressionRow[V any] struct{ Value V }
type expressionFields[V any] struct {
	Row[expressionRow[V]]
	Value Field[expressionRow[V], V]
}

func expressionSchema[V any](c codec.Codec[V]) expressionFields[V] {
	return Define(func(b Builder[expressionRow[V]], r *expressionRow[V]) expressionFields[V] {
		return expressionFields[V]{b.Row(), FieldOf(b, &r.Value, orm.Codec(c))}
	})
}

func SourceOf[S any](s SelectionSource[S]) ormcore.Source { return sourceOf(s) }

func QuerySource[S, R any](q *Query[S, R]) *ormcore.Source { return &q.source }

func ScalarSource[S, V any](q *Scalar[S, V]) *ormcore.Source { return &q.source }

func InputSource[S any](q *Input[S]) *ormcore.Source { return &q.source }

func CorrelatedSourceCore[O, I any](c *CorrelatedSource[O, I]) *ormcore.Correlation { return &c.core }

func CorrelatedScalarCore[O, I, V any](c *CorrelatedScalar[O, I, V]) *ormcore.Correlation {
	return &c.core
}

func CursorQueryCore[R any](c CursorQuery[R]) ormcore.ResultCursor { return c.core }

func ValueCursorQueryCore[V any](c ValueCursorQuery[V]) ormcore.ResultCursor { return c.core }

func RecordReadCore[M, R any](r RecordRead[M, R]) ormcore.RecordSource { return r.core }

func ValueSetQueryCore[V any](s ValueSetQuery[V]) ormcore.RecordSource { return s.core }

func SetQueryCore[R any](s SetQuery[R]) ormcore.RecordSource { return s.core }
