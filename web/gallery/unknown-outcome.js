// The one three-way decision for a write whose answer never arrived.
//
//   base      — the last state the server confirmed before the write
//   submitted — what the lost request carried
//   server    — what a later read finds
//
//   server == submitted  the write landed: submitted becomes the base
//   server == base       it did not land: base stands, mine stays unsaved
//   anything else        a real conflict: someone else moved it
//
// Until that read, what is on screen (mine) is unsaved work whenever it
// differs from EITHER base or submitted: comparing only against base is
// what let an untick after a lost approval read back as "nothing to
// apply" while the server kept the submitted value, and comparing only
// against submitted would call a landed write unsaved forever.
//
// `equals` compares one section's values (a choices object, a pair of
// revisions, a field). Saved data does not call this: its writes carry
// the server-honoured write name from Exh-3qkq, so the server makes the
// same decision on the resend itself.
export function reconcileUnknown({ base, submitted, server }, equals = Object.is) {
  if (equals(server, submitted)) return 'landed';
  if (equals(server, base)) return 'not-landed';
  return 'conflict';
}

export function differsFromAny(value, known, equals = Object.is) {
  return known.some(candidate => !equals(value, candidate));
}
