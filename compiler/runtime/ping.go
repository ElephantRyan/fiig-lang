package runtime

import (
	"context"

	"fiig-lang/compiler/logging"
	"fiig-lang/compiler/types"
)

// pingDatabase is Database.ping() (ADR 0156): whether the database answers
// `SELECT 1`, on the transaction's connection inside one. Every way it can
// fail to answer is false, logged as a warning, where any other call would
// fault, so a health check can report the database down and go on. A
// database nothing provides is still a fault: that is the host's mistake,
// not the database's state.
func (in *Interp) pingDatabase(ctx context.Context) (Value, bool, *Fault) {
	var f *Fault
	if tx, ok := lookupActiveTx(ctx, types.DatabaseName); ok {
		_, f = tx.Call(ctx, "execute", []Value{Str("SELECT 1")})
	} else {
		p, ok := in.Capabilities.LookupIn(ctx, types.DatabaseName)
		if !ok {
			_, f = in.Capabilities.Call(ctx, types.DatabaseName, "ping", nil)
			return nil, false, f
		}
		_, f = p.Call(ctx, "execute", []Value{Str("SELECT 1")})
	}
	if f != nil {
		Log.Logf(logging.Warn, logging.EventRuntime, nil, "fiig: Database.ping: %s", f.Message)
		return Bool(false), false, nil
	}
	return Bool(true), false, nil
}
