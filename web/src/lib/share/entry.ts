/**
 * Where publishing several sessions starts: the publish page's choose step.
 * /share stays outside the section registry, so no sidebar item or palette
 * entry links to it. The home header's publish action, the kickstart's last
 * step, and the single-session publish page's "publish several" link send
 * people here.
 */
export const SHARE_CHOOSE_ROUTE = '/share?step=select';

/** The home header's label for that action, shared with its tests. */
export const SHARE_CHOOSE_LABEL = 'publish sessions';
