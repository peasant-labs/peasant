import { render, type RenderResult } from '@testing-library/react';
import type { ReactElement } from 'react';
import { PublishProvider } from '@/contexts/PublishContext';

/** Renders a session list with the publish state above it, as the app shell mounts it. */
export const renderList = (list: ReactElement): RenderResult => render(list, { wrapper: PublishProvider });
