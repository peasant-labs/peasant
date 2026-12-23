/** GitHub issue-form URL builder with deterministic length capping. */

import {
  FeedbackKind,
  IssueFormFieldId,
  type FeedbackContextInfo,
  type IssueDraftInput,
  type PickedElementInfo,
} from './types';

export const MAX_ISSUE_URL_LENGTH = 7500;
export const DEFAULT_REPO_ISSUES_URL = 'https://github.com/peasant-labs/peasant/issues/new';

const TRUNCATION_SUFFIX = '… [truncated]';
const SINGLE_IMAGE_PLACEHOLDER = '<!-- paste image -->';
const SATISFACTION_COMMENT = '<!-- optional: what would ensure user satisfaction -->';
const PROBLEM_SECTION_HEADING = 'Problem Statement';
const EXPECTATIONS_SECTION_HEADING = 'User Requirements and Expectations';

const TOP_HEADING_BY_KIND: Readonly<Record<FeedbackKind['wire'], string>> = Object.freeze({
  [FeedbackKind.Problem.wire]: '# Bug Report',
  [FeedbackKind.Feature.wire]: '# Feature Request',
});

const PROBLEM_PROMPT_BY_KIND: Readonly<Record<FeedbackKind['wire'], string>> = Object.freeze({
  [FeedbackKind.Problem.wire]: '<!-- what happened -->',
  [FeedbackKind.Feature.wire]: '<!-- what is the problem or need? -->',
});

const EXPECTATIONS_PROMPT_BY_KIND: Readonly<Record<FeedbackKind['wire'], string>> = Object.freeze({
  [FeedbackKind.Problem.wire]: '<!-- what was the expected behaviour, bullet points. -->',
  [FeedbackKind.Feature.wire]: '<!-- what should peasant do instead? bullet points. -->',
});

// Each prompt is followed by a worked example, also as an HTML comment, so the
// example guides the reporter on GitHub without showing in the posted issue.
const PROBLEM_EXAMPLE_BY_KIND: Readonly<Record<FeedbackKind['wire'], string>> = Object.freeze({
  [FeedbackKind.Problem.wire]: "<!-- example:\n1. open a session from home.\n2. click \"share\".\n3. the dialog closes and the session is not shared. no error is shown.\n-->",
  [FeedbackKind.Feature.wire]: "<!-- example: in a long session, I lose my place every time I open a tool call. -->",
});

const EXPECTATIONS_EXAMPLE_BY_KIND: Readonly<Record<FeedbackKind['wire'], string>> = Object.freeze({
  [FeedbackKind.Problem.wire]: "<!-- example:\n- the dialog stays open until sharing finishes.\n- if sharing fails, an error says why and how to fix it.\n-->",
  [FeedbackKind.Feature.wire]: "<!-- example:\n- opening a tool call keeps my scroll position.\n- a \"back to where I was\" control returns me to the last turn I read.\n-->",
});

export interface IssueUrlResult {
  readonly url: string;
  readonly body: string;
  readonly template: string;
  readonly truncated: boolean;
}

export function templateForKind(kind: FeedbackKind): string {
  return kind.template;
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

export function formatElementBlock(target: PickedElementInfo | null, index = 0, imageNumber = index + 1): string {
  if (!target) {
    return '';
  }
  const n = index + 1;
  const lines = [
    `element ${n} (image ${imageNumber}): ${target.label}`,
    `section: ${target.section}`,
    `selector: ${target.selector}`,
    `box: ${Math.round(target.box.width)}x${Math.round(target.box.height)} at (${Math.round(target.box.left)}, ${Math.round(target.box.top)})`,
  ];
  if (target.textSnippet) {
    lines.push(`text: ${target.textSnippet}`);
  }
  return lines.join('\n');
}

function formatOmittedNote(omittedCount: number): string {
  return `${omittedCount} more ${omittedCount === 1 ? 'element' : 'elements'} omitted`;
}

function fenceTextBlock(content: string): string {
  const longestFence = Math.max(2, ...(content.match(/`+/g) ?? []).map((run) => run.length));
  const fence = '`'.repeat(longestFence + 1);
  return `${fence}text\n${content}\n${fence}`;
}

function formatImagePlaceholders(imageCount: number): string {
  if (imageCount <= 0) {
    return SINGLE_IMAGE_PLACEHOLDER;
  }
  return Array.from({ length: imageCount }, (_, index) => `<!-- paste image ${index + 1} -->`).join('\n');
}

function formatPickedElementsDetails(
  elements: readonly PickedElementInfo[],
  keptCount: number,
  elementImageNumbers?: Readonly<Record<number, number>>,
): string {
  const clamped = Math.max(0, Math.min(keptCount, elements.length));
  const elementParts = elements
    .slice(0, clamped)
    .map((el, index) => fenceTextBlock(formatElementBlock(el, index, elementImageNumbers?.[el.id] ?? index + 1)));
  const omittedCount = elements.length - clamped;
  if (omittedCount > 0) {
    elementParts.push(formatOmittedNote(omittedCount));
  }
  return `<details><summary>picked elements</summary>\n\n${elementParts.join('\n\n')}\n\n</details>`;
}

function formatProblemSectionContent(kind: FeedbackKind, imageCount: number): string {
  return `${formatImagePlaceholders(imageCount)}\n\n${PROBLEM_PROMPT_BY_KIND[kind.wire]}\n${PROBLEM_EXAMPLE_BY_KIND[kind.wire]}`;
}

function formatEnvironmentSectionContent(
  environmentText: string,
  elements: readonly PickedElementInfo[],
  keptCount: number,
  elementImageNumbers: Readonly<Record<number, number>> | undefined,
  includeDetails = true,
): string {
  const parts: string[] = [fenceTextBlock(environmentText)];
  if (elements.length > 0 && includeDetails) {
    parts.push(formatPickedElementsDetails(elements, keptCount, elementImageNumbers));
  }
  return parts.join('\n\n');
}

function formatExpectationsSectionContent(kind: FeedbackKind): string {
  return `${EXPECTATIONS_PROMPT_BY_KIND[kind.wire]}\n${EXPECTATIONS_EXAMPLE_BY_KIND[kind.wire]}\n\n${SATISFACTION_COMMENT}`;
}

function formatIssueBody(
  kind: FeedbackKind,
  problemContent: string,
  environmentContent: string,
): string {
  return [
    TOP_HEADING_BY_KIND[kind.wire],
    `## ${PROBLEM_SECTION_HEADING}\n\n${problemContent}`,
    `## ${EXPECTATIONS_SECTION_HEADING}\n\n${formatExpectationsSectionContent(kind)}`,
    `## ${IssueFormFieldId.Environment.label}\n\n${environmentContent}`,
  ].join('\n\n');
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

function shrinkFieldToFit<T>(
  raw: string,
  buildCandidate: (candidate: string) => { url: string; payload: T },
  maxLength: number,
): { value: string; url: string; payload: T; fits: boolean } {
  if (raw === '') {
    const built = buildCandidate('');
    return { value: '', url: built.url, payload: built.payload, fits: built.url.length <= maxLength };
  }

  const minBuilt = buildCandidate(TRUNCATION_SUFFIX);
  if (minBuilt.url.length > maxLength) {
    return { value: TRUNCATION_SUFFIX, url: minBuilt.url, payload: minBuilt.payload, fits: false };
  }

  let low = 0;
  let high = raw.length;
  let bestValue = TRUNCATION_SUFFIX;
  let bestBuilt = minBuilt;

  while (low <= high) {
    const mid = Math.floor((low + high) / 2);
    const candidate = `${sliceCodeUnitSafe(raw, mid)}${TRUNCATION_SUFFIX}`;
    const candidateBuilt = buildCandidate(candidate);
    if (candidateBuilt.url.length <= maxLength) {
      bestValue = candidate;
      bestBuilt = candidateBuilt;
      low = mid + 1;
    } else {
      high = mid - 1;
    }
  }

  return { value: bestValue, url: bestBuilt.url, payload: bestBuilt.payload, fits: true };
}

export function buildGitHubIssueUrl(
  input: IssueDraftInput,
  baseUrl: string = DEFAULT_REPO_ISSUES_URL,
  maxLength: number = MAX_ISSUE_URL_LENGTH,
): IssueUrlResult {
  const template = templateForKind(input.kind);
  const title = input.title.trim() || input.kind.label;
  const environmentText = formatEnvironmentBlock(input.context);
  const fullElementCount = input.elements.length;
  const separator = baseUrl.includes('?') ? '&' : '?';

  const encodeUrl = (
    elements: readonly PickedElementInfo[],
    keptCount: number,
    titleText: string,
    includeDetails = true,
  ): { url: string; payload: string } => {
    const problemContent = formatProblemSectionContent(input.kind, input.imageCount);
    const environmentContent = formatEnvironmentSectionContent(
      environmentText,
      elements,
      keptCount,
      input.elementImageNumbers,
      includeDetails,
    );
    const bodyText = formatIssueBody(input.kind, problemContent, environmentContent);
    const params = new URLSearchParams();
    params.set('template', template);
    params.set('title', titleText);
    // Prefill only System Information (`environment`) alongside `template` and `title`.
    // Leaving `details` and `body` out prevents GitHub Issue Forms from clearing
    // user-typed text or pasted screenshots in Details.
    params.set(IssueFormFieldId.Environment.wire, environmentContent);
    return {
      url: `${baseUrl}${separator}${params.toString()}`,
      payload: bodyText,
    };
  };

  const initial = encodeUrl(input.elements, fullElementCount, title);
  if (initial.url.length <= maxLength) {
    return { url: initial.url, body: initial.payload, template, truncated: false };
  }

  if (fullElementCount >= 1) {
    // Drop trailing element blocks first (keeping at least element 1 so its snippet can shrink next).
    for (let kept = fullElementCount - 1; kept >= 1; kept -= 1) {
      const candidate = encodeUrl(input.elements, kept, title, true);
      if (candidate.url.length <= maxLength) {
        return { url: candidate.url, body: candidate.payload, template, truncated: true };
      }
    }

    // Shorten the remaining element's textSnippet before dropping the last element block.
    const firstEl = input.elements[0];
    if (firstEl.textSnippet !== '') {
      const shrunkSnippet = shrinkFieldToFit(
        firstEl.textSnippet,
        (candidateSnippet) =>
          encodeUrl([{ ...firstEl, textSnippet: candidateSnippet }, ...input.elements.slice(1)], 1, title, true),
        maxLength,
      );
      if (shrunkSnippet.fits) {
        return { url: shrunkSnippet.url, body: shrunkSnippet.payload, template, truncated: true };
      }

      const emptySnippet = encodeUrl(
        [{ ...firstEl, textSnippet: '' }, ...input.elements.slice(1)],
        1,
        title,
        true,
      );
      if (emptySnippet.url.length <= maxLength) {
        return { url: emptySnippet.url, body: emptySnippet.payload, template, truncated: true };
      }
    }

    // Drop the last element as well, keeping the omission note.
    const omittedAll = encodeUrl(input.elements, 0, title, true);
    if (omittedAll.url.length <= maxLength) {
      return { url: omittedAll.url, body: omittedAll.payload, template, truncated: true };
    }
  }

  // Last-resort cap fallback for tiny custom maxLength: drop details block, then shrink title,
  // and if even that exceeds maxLength return a minimal template-only URL (capped to maxLength).
  const withoutDetails = encodeUrl(input.elements, 0, title, false);
  if (withoutDetails.url.length <= maxLength) {
    return { url: withoutDetails.url, body: withoutDetails.payload, template, truncated: true };
  }

  const shrunkTitle = shrinkFieldToFit(
    title,
    (candidateTitle) => encodeUrl(input.elements, 0, candidateTitle, false),
    maxLength,
  );
  if (shrunkTitle.fits) {
    return { url: shrunkTitle.url, body: shrunkTitle.payload, template, truncated: true };
  }

  const emptyTitle = encodeUrl(input.elements, 0, '', false);
  if (emptyTitle.url.length <= maxLength) {
    return { url: emptyTitle.url, body: emptyTitle.payload, template, truncated: true };
  }

  const minimalParams = new URLSearchParams();
  minimalParams.set('template', template);
  const minimalUrl = `${baseUrl}${separator}${minimalParams.toString()}`;
  const cappedUrl =
    minimalUrl.length <= maxLength
      ? minimalUrl
      : baseUrl.length <= maxLength
        ? baseUrl
        : sliceCodeUnitSafe(minimalUrl, maxLength);

  return { url: cappedUrl, body: withoutDetails.payload, template, truncated: true };
}
