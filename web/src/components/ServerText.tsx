import type { ReactNode } from 'react';
import type { WebFault } from '@/lib/faults';
import { feedbackMaskProps } from '@/lib/feedback/masking';
import { MaskCategory } from '@/lib/feedback/types';

/**
 * Words that came from the server or the system, such as an error's reason. They can
 * hold a path, a project, a branch or a person's name, so a feedback screenshot hides
 * them. Peasant's own sentences stay outside of it: they are what makes a report useful.
 */
export function ServerText({ children }: { children: ReactNode }) {
  return <span {...feedbackMaskProps(MaskCategory.SensitiveInputs)}>{children}</span>;
}

/** A fault's sentence, with only the server's part of it as `ServerText`. */
export function FaultText({ fault: { message, evidence } }: { fault: WebFault }) {
  const detail = 'detail' in evidence ? evidence.detail : '';
  // A connection that closed has a detail that its sentence leaves out.
  const at = detail === '' ? -1 : message.indexOf(detail);
  if (at === -1) return message;
  return (
    <>
      {message.slice(0, at)}
      <ServerText>{detail}</ServerText>
      {message.slice(at + detail.length)}
    </>
  );
}
