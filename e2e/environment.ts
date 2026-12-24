// Only the test launcher and fixture clients use these throwaway credentials.
// Browser contexts authenticate normally; never attach the bearer globally.
export const appOrigin = `http://127.0.0.1:${process.env.JIGSMITH_E2E_APP_PORT || '18080'}`;
export const renderOrigin = `http://127.0.0.1:${process.env.JIGSMITH_E2E_RENDER_PORT || '18081'}`;
export const serviceToken = 'jigsmith-e2e-only-token';
export const owner = { username: 'admin', password: 'changeme' };
