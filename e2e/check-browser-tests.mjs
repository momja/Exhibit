import { readFileSync } from 'node:fs';

// A green `go test` can include skipped browser tests. Require the existing
// Stimulus integrations to actually pass, without changing their local opt-in.
const required = new Set([
  'TestSearchTabBrowser',
  'TestActionMenuBrowser',
  'TestGalleryActionMenuDuplicationBrowser',
  'TestTagModalBrowser',
  'TestModalInterfaceBrowser',
  'TestShareModalBrowser',
  'TestShareModalTransactionsBrowser',
  'TestAgentSettingsBrowser',
  // The agent workspace's split pane and its preview swap went with the page
  // (Exh-xj41). What they covered — a stable frame, relay consent and reload
  // policy, the composer at phone widths and enlarged text — is asserted on the
  // artifact page that replaced them.
  'TestDirectOpenModalBrowser',
  'TestDirectOpenPendingBrowser',
  'TestRelayBrowserBindsChannelsToDocumentsAndNeverRendersAPIBytes',
  'TestConnectionArtifactPickerBrowser',
  'TestConnectionManagedSignInBrowser',
  'TestAgentReviewOnReturnBrowser',
  'TestAgentReviewBackgroundTabBrowser',
  'TestAgentConfirmationViewerBrowser',
  'TestAgentReconnectFromReviewBrowser',
  'TestConnectionDirectoryRefusalBrowser',
  'TestInitialModifySuggestionBrowser',
  'TestModifyDismissalDuringReviewBrowser',
  'TestAgentSuggestionDuringHeldReviewBrowser',
  'TestAgentReviewRefusalBrowser',
  'TestAgentDismissalOnReturnBrowser',
  'TestRefreshedReviewDismissalBrowser',
  'TestReopenedReviewDismissalBrowser',
  'TestMixedAgentReviewBrowser',
  'TestMissedSharedServiceBrowser',
  'TestArtifactConnectionReviewBrowser',
  'TestArtifactConnectionReviewOAuthBrowser',
  'TestMCPBriefingJourneyBrowser',
  'TestMCPReviewWithoutConnectionsBrowser',
  'TestMCPBackgroundReviewBrowser',
  'TestMCPReviewViewerChangeBrowser',
  'TestMCPManualReviewPromptTimingBrowser',
  'TestMCPStaleRuntimeApprovalBrowser',
  'TestMCPCustomDesignAndOptInBrowser',
  'TestCustomConnectionSuggestionBrowser',
  'TestConnectionsToChatBrowser',
  'TestPersonalConnectionsBrowser',
  'TestMobileTargetsBrowser',
  'TestMobileConsentBrowser',
  'TestEnlargedFieldsBrowser',
  'TestFilterModalBrowser',
  'TestAdminEntitlementModalBrowser',
  'TestEditorLeaveModalBrowser',
  'TestEditorModalLifecycleBrowser',
  'TestNetworkModalBrowser',
  'TestDownloadModalBrowser',
  'TestClipboardModalBrowser',
  'TestLinkModalBrowser',
  'TestMediaModalBrowser',
  'TestLocationModalBrowser',
  'TestPermissionModalStackBrowser',
  'TestClerkPlaceholderBrowser',
  'TestClerkPlaceholderFailureBrowser',
  'TestClerkPlaceholderReconnectBrowser',
  // The agent conversation lives in Modify on the artifact page (Exh-xj41):
  // its streamed Markdown, its saved transcripts in History with the version
  // preview, and the notice slots beside them.
  'TestModifyMarkdownBrowser',
  'TestModifyPreviewRefreshBrowser',
  'TestTranscriptBrowserInModify',
  'TestBoilingIndicatorBrowser',
  // Every copyField: native scrollport, touch, Home and End, and copy.
  'TestCopyFieldBrowser',
]);
for (const line of readFileSync(new URL('./artifacts/go-tests.jsonl', import.meta.url), 'utf8').split('\n').filter(Boolean)) {
  const event = JSON.parse(line);
  if (event.Package !== 'github.com/momja/Jigsmith/internal/api' || !required.has(event.Test)) continue;
  if (event.Action === 'skip' || event.Action === 'fail') throw new Error(`${event.Test} ${event.Action}: required browser coverage did not pass.`);
  if (event.Action === 'pass') required.delete(event.Test);
}
if (required.size) throw new Error(`Missing required browser results: ${[...required].join(', ')}`);
console.log('All required Stimulus Chromium integrations executed and passed.');
