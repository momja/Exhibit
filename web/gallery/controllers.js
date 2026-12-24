import ArtifactExportController from './artifact-export-controller.js';
import ArtifactStarsController from './artifact-stars-controller.js';
// One application per document. ES modules run once, including when multiple
// page scripts import this entry point. Register new shared controllers here.
import { Application } from '../stimulus/stimulus.js';
import ActionSettingsController from './action-settings-controller.js';
import ActionMenuController from './action-menu-controller.js';
import ModalController from './modal-controller.js';
import ColorPickerController from './color-picker-controller.js';
import CapabilityPopoverController from './capability-popover-controller.js';
import AccessReviewController from './access-review-controller.js';
import RelayHostController from './relay-host-controller.js';
import ConnectionsController from './connections-controller.js';
import UnsavedChangesController from './unsaved-changes-controller.js';
import HomeEditorController from './home-editor-controller.js';
import HomeTemplatesController from './home-templates-controller.js';
import SettingsNavigationController from './settings-navigation-controller.js';

import ClerkController from './clerk-controller.js';
import AccountDeletionController from './account-deletion-controller.js';

export const application = Application.start();
application.register('action-settings', ActionSettingsController);
application.register('action-menu', ActionMenuController);
application.register('modal', ModalController);
application.register('color-picker', ColorPickerController);
application.register('capability-popover', CapabilityPopoverController);
application.register('unsaved-changes', UnsavedChangesController);
application.register('home-editor', HomeEditorController);
application.register('home-templates', HomeTemplatesController);
application.register('settings-navigation', SettingsNavigationController);

application.register('clerk', ClerkController);
application.register('account-deletion', AccountDeletionController);

import FilterSheetController from './filter-sheet-controller.js';
application.register('filter-sheet', FilterSheetController);

import FloatingHeaderController from './floating-header-controller.js';
application.register('floating-header', FloatingHeaderController);

import GalleryController from './gallery-controller.js';
import GallerySpaceController from './gallery-space-controller.js';
application.register('gallery', GalleryController);
application.register('gallery-space', GallerySpaceController);

import SpaceTabsController from './space-tabs-controller.js';
application.register('space-tabs', SpaceTabsController);
import AppHeaderController from './app-header-controller.js';
application.register('app-header', AppHeaderController);
import ScrollChromeController from './scroll-chrome-controller.js';
application.register('scroll-chrome', ScrollChromeController);
application.register('relay-host', RelayHostController);
application.register('access-review', AccessReviewController);
application.register('connections', ConnectionsController);

application.register('artifact-stars', ArtifactStarsController);
application.register('artifact-export', ArtifactExportController);


import LibraryLookController from './library-look-controller.js';
application.register('library-look', LibraryLookController);

import CopyFieldController from './copy-field-controller.js';
application.register('copy-field', CopyFieldController);

import HelpTipController from './help-tip-controller.js';
application.register('help-tip', HelpTipController);

import AgentSettingsController from './agent-settings-controller.js';
application.register('agent-settings', AgentSettingsController);

import AgentQuestionsController from './agent-questions-controller.js';
application.register('agent-questions', AgentQuestionsController);

import AgentPermissionController from './agent-permission-controller.js';
application.register('agent-permission', AgentPermissionController);

import AgentAPIConnectorController from './agent-api-connector-controller.js';
application.register('agent-api-connector', AgentAPIConnectorController);

import AgentThemeController from './agent-theme-controller.js';
application.register('agent-theme', AgentThemeController);

// Only pages that render Modify download its composer, pen, and agent session.
if (document.querySelector('[data-controller~="modify-shell"]')) {
  import('./modify-shell-controller.js').then(({ default: ModifyShellController }) => {
    application.register('modify-shell', ModifyShellController);
  });
}

import ThemeStripController from './theme-strip-controller.js';
application.register('theme-strip', ThemeStripController);

import ThemeUpdateController from './theme-update-controller.js';
application.register('theme-update', ThemeUpdateController);
