package store

import (
	"context"
	"database/sql"
)

// PortableOperation is one committed command, as its receipt records it: the
// identity the commit bound, the revision it produced, and the answer it left
// for the caller.
//
// It is what makes a retry answerable *before* anything runs. A handler re-run
// to discover that its command already landed is a second execution — it reads
// whatever the state says now, it validates against whatever the source declares
// now, and it may refuse or decide differently. The receipt is the only place
// that says what the first attempt was told, so a caller asks for it first
// (mct-ioe4).
type PortableOperation struct {
	// CommandFingerprint is the command identity the commit bound: opaque, a
	// token to compare for equality and nothing more. A commit that names one
	// stores it, and a later commit of the same operation id is a replay only if
	// it names the same one.
	CommandFingerprint string
	// Revision is the revision the recorded commit produced — the one to answer
	// a retry with, even if later commits have moved the state on since. A
	// replay changes nothing, so it must not report today's revision as if this
	// command had produced it.
	Revision string
	// Result is what the action answered then, verbatim. Empty on a retired
	// receipt: the operation is still recognised as landed, but its payload has
	// outlived the live window (MaxPortableOperationReceipts) and is not kept.
	Result string
	// Retired says the identity outlived its result. A caller reports "this
	// already happened" without pretending to know what it said.
	Retired bool
}

// ReadPortableOperation answers whether one operation id has already committed
// for this viewer on this artifact, and with what. A nil answer with a nil error
// means "no receipt": this command has not landed for this principal.
//
// It is the read half of the receipt CommitPortableState writes and checks, and
// it answers whatever the artifact says *now* — a protocol that has since been
// turned off, a source that has since been edited, a state that has since been
// deleted. None of those unmake a command that already committed, and a retry
// has to be answered from where the command actually landed rather than from
// what a re-run would produce against the current document.
//
// Authorization is the state methods' rule and the answer is scoped to the
// principal those rows belong to, so one viewer's operation id can never surface
// another's command; an artifact the viewer cannot read is ErrNotFound, exactly
// as it is for the two methods beside it.
func (s *SQLiteStore) ReadPortableOperation(ctx context.Context, viewerID ViewerID, artifactID, operationID string) (*PortableOperation, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	scope, err := s.portableTarget(ctx, tx, viewerID, artifactID)
	if err != nil {
		return nil, err
	}
	// An empty or oversized id cannot match a row: a commit refuses to record
	// one, so "no receipt" is the honest answer rather than an argument error a
	// read cannot do anything about.
	receipt, recorded, err := operationReceiptTx(ctx, tx, artifactID, scope.Principal, operationID)
	if err != nil {
		return nil, err
	}
	if !recorded {
		return nil, nil
	}
	return &PortableOperation{
		CommandFingerprint: receipt.Fingerprint,
		Revision:           receipt.Revision,
		Result:             receipt.Result,
		Retired:            receipt.Retired,
	}, nil
}
