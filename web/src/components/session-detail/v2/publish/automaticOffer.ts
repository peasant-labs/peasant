import { projectNameParts } from '@/lib/quality/utils';

export interface AutomaticOffer {
  /** The session's project as it is stored, "" when it has none. */
  project: string;
  /** The switch starts off because the "offer automatic publishing" setting could not be read. */
  settingUnread: boolean;
}

/**
 * What a person agrees to by turning automatic publishing on. The popup shows it
 * with the switch off and on, and adds who gets the sessions itself. The facts
 * are the installer's and the hook's own:
 *
 * - The hook is written on publish, in the session's repository, which can already
 *   have it: the switch also shows for a session an installed hook leaves out, and
 *   no read the popup makes says whether this session's repository has one. A hook file
 *   peasant did not write is refused and left as it is (internal/githooks).
 * - A push sends the sessions started since then, without a review
 *   (planAutoPublish in cmd/peasant).
 */
export function automaticOfferWords({ project, settingUnread }: AutomaticOffer): { description: string; hint: string } {
  const name = projectNameParts(project).name || 'this repository';
  return {
    description: `on every git push, publishes the sessions you start in ${name} from now on, redacted and without asking.`,
    hint: `${settingUnread ? 'your setting could not be read, so this starts off. ' : ''}publishing adds peasant's git hook to ${name} if it isn't there. your own hooks never change.`,
  };
}
