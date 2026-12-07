import { DocsLink } from '@/components/DocsLink';

export function WelcomeStep() {
  return (
    <div className="ks-stop ks-welcome">
      <h2 className="ks-title">welcome to peasant</h2>
      <div>
        <DocsLink topic="overview" variant="inline">read the peasant docs</DocsLink>
      </div>
      <ol className="ks-intro ks-glossary" aria-label="glossary">
        <li><strong>transcripts.</strong> records of prompts, responses, and tool activity from a coding agent session.</li>
        <li><strong>harvest.</strong> find recorded sessions on this computer and import the ones you select into peasant.</li>
        <li><strong>redaction.</strong> replace matched sensitive details, such as secrets and personal information, before publishing.</li>
        <li><strong>publishing.</strong> upload a redacted copy to peasant online. a published transcript can be private.</li>
        <li><strong>sharing.</strong> give other people access to a published transcript, for example through a collective.</li>
      </ol>
    </div>
  );
}
