import { expect, it } from 'vitest';
import { loadNamedCases } from '@/test/namedCases';
import { automaticOfferWords } from './automaticOffer';

const FIXTURE = 'src/components/session-detail/v2/publish/testdata/automatic-offer.yaml';

interface OfferCase { name: string; project: string; unread?: boolean; what: string; hint: string }

it.each(loadNamedCases<OfferCase>(FIXTURE).map((one) => [one.name, one] as const))(
  'what turning automatic publishing on does: %s',
  (_name, { project, unread, what, hint }) => {
    expect(automaticOfferWords({ project, settingUnread: unread === true })).toEqual({ description: what, hint });
  },
);
