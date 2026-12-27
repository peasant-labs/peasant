import '@/app/home.css';

/** What a search found, in one line: how many, or that nothing matches. `found` is null when it found nothing. */
export function FoundLine({ words, found, what = 'sessions' }: { words: string; found: string | null; what?: string }) {
  return found === null
    ? <p className="home-empty" role="status">no {what} match &ldquo;{words}&rdquo;.</p>
    : <p className="session-count" role="status">{found}</p>;
}
