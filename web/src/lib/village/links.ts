/** The peasant online address, when the server does not name one. */
export function defaultOnlineUrl(): string {
  return process.env.NEXT_PUBLIC_COMMONS_URL ?? 'https://village.peasantlabs.org';
}

/** Where peasant online lists the collectives a reader can create or join. */
const ONLINE_COLLECTIVES_PATH = '/collectives';

/**
 * The collectives page on peasant online. The sign-in answer's `villageUrl` is
 * the village API base, not a page a reader can open, so this takes no address
 * from it.
 */
export function onlineCollectivesHref(): string {
  return `${defaultOnlineUrl()}${ONLINE_COLLECTIVES_PATH}`;
}

/** Where peasant online serves its privacy notice. */
const ONLINE_PRIVACY_NOTICE_PATH = '/privacy';

/**
 * The privacy notice on peasant online, which says what publishing shares. It
 * is the page `peasant village push` and kickstart name from the same commons
 * web base (`CommonsNoticeURL` in internal/defaults); the publish popup links it
 * beside the publish action.
 */
export function privacyNoticeHref(): string {
  return `${defaultOnlineUrl()}${ONLINE_PRIVACY_NOTICE_PATH}`;
}

/** The peasant docs. */
export const DOCS_URL = 'https://peasantlabs.org/docs';
