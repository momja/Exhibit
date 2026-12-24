package api

// Private conversation attachments are opt-in for new sends (Exh-b81t).
// Reading and removing already-saved files stay available whatever this switch
// says; it only decides whether Modify may new-stage or send conversation
// files. New sends are default off while each provider path's lifecycle is
// verified (docs/deployment.md).
const envModifyAttachmentsEnabled = "MODIFY_ATTACHMENTS_ENABLED"

// ModifyAttachmentsFromEnv reads the opt-in switch with the shared fail-closed
// boolean parser: true/1/yes/on enable; an unset, false or unrecognized value
// disables and is logged by envBool.
func ModifyAttachmentsFromEnv() bool { return envBool(envModifyAttachmentsEnabled) }
