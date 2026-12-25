/**
 * How recently a session must have been active to be drawn in the first-sessions
 * list. The set is closed and nominal: a select's value is parsed here, and the
 * rest of the page compares members, never strings.
 */
export class LastActive {
  private constructor(
    /** What the select holds. */
    readonly value: string,
    readonly label: string,
    /** The most days since the last activity, or null for any time. */
    readonly days: number | null,
  ) {}

  static readonly AnyTime = new LastActive('any', 'any time', null);
  static readonly Week = new LastActive('7', 'past 7 days', 7);
  static readonly Month = new LastActive('30', 'past 30 days', 30);
  static readonly Quarter = new LastActive('90', 'past 90 days', 90);

  static readonly all: readonly LastActive[] = Object.freeze([LastActive.AnyTime, LastActive.Week, LastActive.Month, LastActive.Quarter]);

  static parse(raw: string): LastActive {
    const found = LastActive.all.find((member) => member.value === raw);
    if (found === undefined) throw new Error(`last active: ${JSON.stringify(raw)} is not one of ${LastActive.all.map((member) => member.value).join(', ')}`);
    return found;
  }
}
