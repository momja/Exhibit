import { application } from './controllers.js';
import ModifyShellController from './modify-shell-controller.js';

// Modify mode registers its controller only on the page that renders it (the
// owner's artifact page, Exh-64uv), so no other page downloads the pen, the
// composer or the agent session.
application.register('modify-shell', ModifyShellController);
