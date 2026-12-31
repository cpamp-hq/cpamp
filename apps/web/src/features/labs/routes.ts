export const PROXY_DIRECTORY_FEATURE = 'proxy_directory';
export const PROXY_DIRECTORY_SLOT = 'form.proxy-url';

/** The business URL uses a hyphenated slug; authority and pin IDs use the feature ID. */
export function buildLabRoutePath(featureId: string): string {
  return `/labs/${featureId === PROXY_DIRECTORY_FEATURE ? 'proxy-directory' : featureId}`;
}
