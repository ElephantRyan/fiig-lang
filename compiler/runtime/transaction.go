package runtime

import (
	"context"
	"fmt"
	"strconv"

	"fiig-lang/compiler/syntax"
)

// Tx is one open transaction against a capability — itself a
// CapabilityProvider (every call to the same capability made from inside
// the transaction block routes to it, not to the plain provider, so writes
// are visible to later reads in the same block — fiig-lang.md §3.8), plus
// Commit/Rollback to close it out.
type Tx interface {
	CapabilityProvider
	Commit() *Fault
	Rollback() *Fault
}

// TransactionalProvider is a CapabilityProvider that also supports
// `transaction Capability { ... }` blocks. A provider that doesn't
// implement this (most simulated/test providers) simply can't back a
// transaction block — evalTransaction reports that as a Fault rather than
// silently falling back to pass-through execution, now that real
// transaction semantics exist to fall back *to*.
type TransactionalProvider interface {
	CapabilityProvider
	// Begin opens a transaction with the block's options.
	Begin(ctx context.Context, opts TxOptions) (Tx, *Fault)
}

// TxOptions is what a transaction block's header says.
type TxOptions struct {
	// Isolation is "serializable", "repeatableRead", or "" for the
	// database's default (ADR 0088 §6).
	Isolation string
	// ReadOnly is `readOnly`: a write inside faults (ADR 0119 §4).
	ReadOnly bool
}

// activeTx is a context value: the Tx currently open for one specific
// capability, set for the duration of evalTransaction's call to
// evalBlock. evalQualifiedCall (callexpr.go) checks for one before falling
// back to the plain CapabilityRegistry — this is ADR 0015's "implicit
// transaction binding": no transaction handle is threaded through gateway
// signatures or call sites, a gateway's own `Database.execute(...)` call
// just automatically joins whichever transaction is active for that same
// capability name when it's called from inside one.
type activeTxKey struct{}

type activeTx struct {
	capability string
	tx         Tx
}

func withActiveTx(ctx context.Context, capability string, tx Tx) context.Context {
	return context.WithValue(ctx, activeTxKey{}, activeTx{capability: capability, tx: tx})
}

// lookupActiveTx returns the Tx open for capability in ctx, if evalContext
// is currently inside a `transaction capability { ... }` block for it.
// C2 (compiler/checker: transaction blocks may not nest) guarantees at most
// one activeTx value is ever relevant at a time in a checked program.
func lookupActiveTx(ctx context.Context, capability string) (Tx, bool) {
	v, ok := ctx.Value(activeTxKey{}).(activeTx)
	if !ok || v.capability != capability {
		return nil, false
	}
	return v.tx, true
}

// currentTx is the transaction open in ctx, whatever its capability: a
// savepoint names none, and belongs to the block around it (ADR 0119 §2).
func currentTx(ctx context.Context) (Tx, bool) {
	v, ok := ctx.Value(activeTxKey{}).(activeTx)
	return v.tx, ok
}

// evalSavepoint is `savepoint call(...)` (ADR 0119 §3): the call runs
// between SAVEPOINT and RELEASE, and an Err it returns, or one a `?` in its
// arguments returns, rolls the database back to the savepoint first. A
// fault does nothing here: the transaction rolls back whole.
func (in *Interp) evalSavepoint(ctx context.Context, e *syntax.SavepointExpr, env *Env) (Value, bool, *Fault) {
	return savepointWith(ctx, e, func(ctx context.Context) (Value, bool, *Fault) {
		return in.evalExpr(ctx, e.Call, env)
	})
}

// savepointWith is evalSavepoint with call making the call: the tree
// walk's, or compiled code's (ADR 0154 tier 1).
func savepointWith(ctx context.Context, e *syntax.SavepointExpr, call func(context.Context) (Value, bool, *Fault)) (Value, bool, *Fault) {
	tx, ok := currentTx(ctx)
	if !ok {
		return nil, false, Faultf("savepoint at %s is outside a transaction block", e.Start)
	}
	name := "fiig_savepoint_" + strconv.FormatInt(savepointSeq.Add(1), 10)
	if _, f := tx.Call(ctx, "execute", []Value{Str("SAVEPOINT " + name)}); f != nil {
		return nil, false, f
	}
	v, earlyReturn, f := call(ctx)
	if f != nil {
		return nil, false, f
	}
	if rv, isResult := v.(Result); isResult && !rv.Ok {
		if _, rf := tx.Call(ctx, "execute", []Value{Str("ROLLBACK TO SAVEPOINT " + name)}); rf != nil {
			return nil, false, rf
		}
	}
	if _, rf := tx.Call(ctx, "execute", []Value{Str("RELEASE SAVEPOINT " + name)}); rf != nil {
		return nil, false, rf
	}
	return v, earlyReturn, nil
}

// evalTransaction implements `transaction Capability { ... }` (§3.8) against
// a real TransactionalProvider: Begin, run the body with that Tx active for
// Capability, then decide Commit vs. Rollback from how the body finished —
// mirroring exactly what `?` already means everywhere else in this
// language (compiler/checker/stmt.go's own doc comment: "`?` only ever
// propagates an error unchanged"):
//
//   - A genuine Fault inside the body → Rollback, propagate the Fault.
//   - An early return carrying a typed Err (whether from an explicit
//     `return Err(...)` or a `?` that hit Err) → Rollback, then propagate
//     that Err out of the transaction block exactly like `?` would out of
//     any other block — the transaction's own work never completed, so
//     there's nothing to keep.
//   - Anything else (fell off the end, or an early return that isn't an
//     Err) → Commit.
//
// §3.8's "failure after an earlier commit requires explicit compensation;
// it is not described as rollback" is about a *later* gateway failing after
// *this* block already committed — checkout.fiig's compensation examples
// are workflow-level, outside any transaction block, and this function has
// nothing to do with that case; it only ever decides the fate of the one
// transaction it itself opened.
func (in *Interp) evalTransaction(ctx context.Context, s *syntax.TransactionStmt, env *Env, producingHere bool) (Value, bool, *Fault) {
	return in.transactionWith(ctx, s, env, func(txCtx context.Context) (Value, bool, *Fault) {
		return in.evalBlock(txCtx, s.Body, env.Child(), producingHere)
	})
}

// A txBody runs a transaction block's body once, under txCtx: the tree
// walk's, or compiled code's (ADR 0154 tier 1).
type txBody func(txCtx context.Context) (Value, bool, *Fault)

// transactionWith is evalTransaction with body running the block.
func (in *Interp) transactionWith(ctx context.Context, s *syntax.TransactionStmt, env *Env, body txBody) (Value, bool, *Fault) {
	provider, ok := in.Capabilities.LookupIn(ctx, s.Capability)
	if !ok {
		return nil, false, Faultf("no provider registered for capability %q", s.Capability)
	}
	txProvider, ok := provider.(TransactionalProvider)
	if !ok {
		return nil, false, Faultf("capability %q does not support transactions", s.Capability)
	}
	// ADR 0088 §3-§4: with retry, a block that ends in a retryable
	// failure the program didn't handle runs again from the start, its
	// assigned locals restored, up to Attempts runs in all.
	attempts := max(s.Attempts, 1)
	saved := env.snapshot()
	for attempt := int64(1); ; attempt++ {
		val, returned, fault := in.runTransactionOnce(ctx, txProvider, s, body)
		if fault == nil || !retryable(fault) || attempt >= attempts {
			if fault != nil && attempts > 1 && retryable(fault) {
				fault.Message = fmt.Sprintf("transaction %s gave up after %d attempts: %s", s.Capability, attempts, fault.Message)
			}
			return val, returned, fault
		}
		env.restore(saved)
		in.backoff(attempt - 1)
		if f := checkCancelled(ctx); f != nil {
			return nil, false, f
		}
	}
}

// retryable is a fault from a serialization failure or deadlock (ADR 0087
// §2) that no opted-in call handled.
func retryable(f *Fault) bool {
	return f.Conflict != nil && f.Conflict.Variant == "Retryable"
}

// runTransactionOnce is one attempt: Begin, the block, then Commit or
// Rollback by how it finished.
func (in *Interp) runTransactionOnce(ctx context.Context, txProvider TransactionalProvider, s *syntax.TransactionStmt, body txBody) (Value, bool, *Fault) {
	tx, fault := txProvider.Begin(ctx, TxOptions{Isolation: s.Isolation, ReadOnly: s.ReadOnly})
	if fault != nil {
		return nil, false, fault
	}
	txCtx := withActiveTx(ctx, s.Capability, tx)
	val, returned, blockFault := body(txCtx)
	if blockFault != nil {
		tx.Rollback() // best-effort: the original defect is what gets reported either way.
		return nil, false, blockFault
	}
	if returned {
		if rv, isResult := val.(Result); isResult && !rv.Ok {
			if rbFault := tx.Rollback(); rbFault != nil {
				return nil, false, rbFault
			}
			return val, true, nil
		}
	}
	if commitFault := tx.Commit(); commitFault != nil {
		return nil, false, commitFault
	}
	return val, returned, nil
}

// Every provider in this package that backs `transaction` blocks: a
// changed Begin signature fails here at compile time, not as "does not
// support transactions" at run time.
var _ TransactionalProvider = (*DriverProvider)(nil)
