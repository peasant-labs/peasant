/** GitHub issue-form URL builder with deterministic length capping. */

import {
  IssueFormFieldId,
  type FeedbackContextInfo,
  type IssueDraftInput,
  type PickedElementInfo,
} from './types';

export const MAX_ISSUE_URL_LENGTH = 7500;
export const FEEDBACK_REPOSITORY = 'peasant-labs/peasant';
export const DEFAULT_REPO_ISSUES_URL = `https://github.com/${FEEDBACK_REPOSITORY}/issues/new`;

const TRUNCATION_SUFFIX = '… [the rest did not fit in the link]';
const PAGE_NAME = 'the page';

export interface IssueUrlResult {
  readonly url: string;
  /** The whole text of the issue, even when the link holds only its start. */
  readonly details: string;
  /** What peasant adds about the page and the version, exactly as the link carries it. */
  readonly environment: string;
  /** The same as `environment`, to read in the panel: without the Markdown fences. */
  readonly added: string;
  /** Whether the end of `details` was left out of the link. */
  readonly truncated: boolean;
}

/** When a report was put together, in local time: "20261223-143205". */
export function reportStamp(now: Date = new Date()): string {
  const two = (value: number) => String(value).padStart(2, '0');
  const day = `${now.getFullYear()}${two(now.getMonth() + 1)}${two(now.getDate())}`;
  return `${day}-${two(now.getHours())}${two(now.getMinutes())}${two(now.getSeconds())}`;
}

/**
 * The name a screenshot is saved under. The issue names it, so the two can be matched.
 * Without the stamp a browser would rename the second report's file, and the name in
 * the issue would be an older screenshot.
 */
export function screenshotFilename(stamp: string, imageNumber: number): string {
  return `peasant-feedback-${stamp}-${imageNumber}.png`;
}

const OPAQUE_ID = /^[0-9a-f][0-9a-f-]{15,}$/i;
const HIDDEN_PART = '[hidden]';

/**
 * A page's address for a public issue: which page it is, without query and hash. After
 * the page, only ids stay: any other part can be a project, branch or file name.
 */
export function publicRoute(route: string): string {
  const [path] = route.split(/[?#]/, 1);
  const [root, page, ...rest] = path.split('/');
  if (page === undefined) return path;
  return [root, page, ...rest.map((part) => (part === '' || OPAQUE_ID.test(part) ? part : HIDDEN_PART))].join('/');
}

export function formatEnvironmentBlock(ctx: FeedbackContextInfo): string {
  return [
    `peasant version: ${ctx.appVersion}`,
    `route: ${publicRoute(ctx.route)}`,
    `viewport: ${ctx.viewport.width}x${ctx.viewport.height}`,
    `theme: ${ctx.theme}`,
    `browser: ${ctx.userAgent}`,
  ].join('\n');
}

/** `route` is where the element was, when that is not the page the report is about. */
export function formatElementBlock(target: PickedElementInfo, imageNumber: number, route: string | null = null): string {
  const lines = [
    `screenshot ${imageNumber}: ${target.name}`,
    ...(route === null ? [] : [`route: ${publicRoute(route)}`]),
    `element: ${target.label}`,
    ...(target.section === '' ? [] : [`section: ${target.section}`]),
    `selector: ${target.selector}`,
    `box: ${Math.round(target.box.width)}x${Math.round(target.box.height)} at (${Math.round(target.box.left)}, ${Math.round(target.box.top)})`,
  ];
  if (target.textSnippet) lines.push(`text: ${target.textSnippet}`);
  return lines.join('\n');
}

function fenceTextBlock(content: string): string {
  const longestFence = Math.max(2, ...(content.match(/`+/g) ?? []).map((run) => run.length));
  const fence = '`'.repeat(longestFence + 1);
  return `${fence}text\n${content}\n${fence}`;
}

/** What the person wrote, then their notes in the order of the screenshots. */
export function formatDetails(input: Pick<IssueDraftInput, 'stamp' | 'description' | 'attachments'>): string {
  const description = input.description.trim();
  if (input.attachments.length === 0) return description;
  const rows = input.attachments.map((item, index) => {
    const name = item.element === null ? `${PAGE_NAME} \`${publicRoute(item.route)}\`` : item.element.name;
    const note = item.note.trim().replace(/\n+/g, '\n   ');
    const head = `${index + 1}. **${name}** (${screenshotFilename(input.stamp, index + 1)})`;
    return note === '' ? head : `${head}\n   ${note}`;
  });
  return `${description}\n\n## Screenshots\n\n${rows.join('\n')}`;
}

/** What peasant adds: the page and version, then the first `kept` picked elements. */
function describeAdded(input: IssueDraftInput, kept: number): Pick<IssueUrlResult, 'environment' | 'added'> {
  const blocks = input.attachments.flatMap((item, index) =>
    item.element === null ? [] : [
      formatElementBlock(item.element, index + 1, item.route === input.context.route ? null : item.route),
    ],
  );
  const parts = [formatEnvironmentBlock(input.context), ...blocks.slice(0, kept)];
  const omitted = blocks.length - Math.min(kept, blocks.length);
  const leftOut = omitted > 0 ? [`${omitted} more ${omitted === 1 ? 'element' : 'elements'} left out`] : [];
  return {
    environment: [...parts.map(fenceTextBlock), ...leftOut].join('\n\n'),
    added: [...parts, ...leftOut].join('\n\n'),
  };
}

function sliceCodeUnitSafe(text: string, maxUnits: number): string {
  if (maxUnits <= 0) return '';
  if (maxUnits >= text.length) return text;
  const lastCode = text.charCodeAt(maxUnits - 1);
  // Avoid splitting a UTF-16 surrogate pair across the truncation boundary.
  if (lastCode >= 0xd800 && lastCode <= 0xdbff) {
    return text.slice(0, maxUnits - 1);
  }
  return text.slice(0, maxUnits);
}

/**
 * The link that opens a filled-in issue. When everything does not fit, what
 * peasant added about the picked elements goes first, and only then the end of
 * the person's own text. `details` always holds all of it.
 */
export function buildGitHubIssueUrl(
  input: IssueDraftInput,
  baseUrl: string = DEFAULT_REPO_ISSUES_URL,
  maxLength: number = MAX_ISSUE_URL_LENGTH,
): IssueUrlResult {
  const details = formatDetails(input);
  const title = input.title.trim() || input.kind.report;
  const link = (text: string, environment: string): string => {
    const params = new URLSearchParams();
    params.set('template', input.kind.template);
    params.set('title', title);
    params.set(IssueFormFieldId.Details.wire, text);
    // The screenshots field stays out of the link. GitHub puts a linked value back
    // over what is typed or pasted in its field, so the screenshots need one that
    // no link fills in.
    params.set(IssueFormFieldId.Environment.wire, environment);
    return `${baseUrl}?${params.toString()}`;
  };

  const elements = input.attachments.filter((item) => item.element !== null).length;
  for (let kept = elements; kept >= 0; kept -= 1) {
    const added = describeAdded(input, kept);
    const url = link(details, added.environment);
    if (url.length <= maxLength) return { url, details, ...added, truncated: false };
  }

  const added = describeAdded(input, 0);
  const { environment } = added;
  let low = 0;
  let high = details.length;
  while (low < high) {
    const middle = Math.ceil((low + high) / 2);
    const fits = link(`${sliceCodeUnitSafe(details, middle)}${TRUNCATION_SUFFIX}`, environment).length <= maxLength;
    if (fits) low = middle;
    else high = middle - 1;
  }
  const url = link(`${sliceCodeUnitSafe(details, low)}${TRUNCATION_SUFFIX}`, environment);
  // A page address or browser name long enough to fill the link by itself: open an empty form.
  const fallback = `${baseUrl}?${new URLSearchParams({ template: input.kind.template }).toString()}`;
  return { url: url.length <= maxLength ? url : fallback, details, ...added, truncated: true };
}
