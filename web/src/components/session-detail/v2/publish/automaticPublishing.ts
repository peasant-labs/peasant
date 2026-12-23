import { AutoPublishEvent as SchemaAutoPublishEvent, AutoPublishHookStatus as SchemaAutoPublishHookStatus, AutoPublishRuleKind as SchemaAutoPublishRuleKind } from '@peasant-labs/schema';
import type { AutoPublishRuleRequest } from '@peasant-labs/schema';
import { installAutoPublishRule, removeAutoPublishRule, saveAutoPublishRule } from '@/lib/api/settings';

/**
 * A local setup failure after the requested transcript publication completed:
 * the step that stopped, why, and what to do. The message joins all three.
 */
export class AutomaticPublishingError extends Error {
  constructor(readonly step: string, readonly cause: string, readonly remedy: string) {
    super(`${step}: ${cause}. ${remedy}`);
    this.name = 'AutomaticPublishingError';
  }
}

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

async function takeRuleBack(ruleId: string): Promise<never> {
  try {
    await removeAutoPublishRule(ruleId);
  } catch (error) {
    throw new AutomaticPublishingError('taking the automatic publishing rule back after the cancel', messageOf(error), 'the transcript was published and the rule was saved; remove it in settings');
  }
  throw new AutomaticPublishingError('setting up automatic publishing', 'the publish was cancelled', 'the transcript was published before that; automatic publishing is off');
}

/**
 * Explicit repository consent uses the stored session target. The server owns
 * resolution and matching; installation uses only its confirmed repository.
 * The same rule id is retained for a retry of a partially completed setup.
 * A cancel during the setup takes the consent back, so the saved rule goes too.
 */
export async function enableAutomaticPublishing(ruleId: string, sessionId: string, collectives: readonly string[], wasCancelled: () => boolean): Promise<void> {
  const request: AutoPublishRuleRequest = { sessionId, events: ['pre-push'], collectives: [...collectives] };
  let rule;
  try {
    rule = await saveAutoPublishRule(ruleId, request);
  } catch (error) {
    throw new AutomaticPublishingError('saving the automatic publishing rule', messageOf(error), 'the transcript was published; check the rule in settings before retrying');
  }
  const audience = new Set(collectives);
  const savedAudience = new Set(rule.collectives);
  if (rule.id !== ruleId || rule.events.length !== 1 || rule.events[0] !== SchemaAutoPublishEvent.PrePush
    || rule.collectives.length !== savedAudience.size || savedAudience.size !== audience.size
    || rule.collectives.some((id) => !audience.has(id))) {
    throw new AutomaticPublishingError('confirming automatic publishing consent', 'peasant returned a different rule, event, or collective audience', 'the transcript was published; review the saved rule in settings');
  }
  if (rule.kind !== SchemaAutoPublishRuleKind.Folder || rule.repositories.length !== 1) {
    throw new AutomaticPublishingError('confirming the repository', 'the rule was saved, but peasant did not confirm exactly one repository for this stored session', 'the transcript was published; review the rule in settings');
  }
  if (wasCancelled()) await takeRuleBack(rule.id);
  let repository;
  try {
    repository = await installAutoPublishRule(rule.id, rule.repositories[0].path);
  } catch (error) {
    throw new AutomaticPublishingError('installing the automatic publishing hook', messageOf(error), 'the transcript was published and the rule was saved; check its hook in settings before retrying');
  }
  const hook = repository.hooks.find((item) => item.event === SchemaAutoPublishEvent.PrePush);
  if (repository.path !== rule.repositories[0].path || hook?.status !== SchemaAutoPublishHookStatus.Installed) {
    const remedy = hook?.remedy?.message;
    throw new AutomaticPublishingError('installing the automatic publishing hook', remedy ?? 'peasant did not confirm an installed pre-push hook', 'the transcript was published and the rule was saved; review its hook in settings');
  }
  // The hook publishes for a rule, so without one it does nothing.
  if (wasCancelled()) await takeRuleBack(rule.id);
}
