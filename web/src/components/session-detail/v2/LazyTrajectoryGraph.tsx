'use client';

import type { ComponentProps } from 'react';
import { TrajectoryGraph } from '@peasant-labs/fairtrade/graph';
import '@xyflow/react/dist/style.css';

export default function LazyTrajectoryGraph(props: ComponentProps<typeof TrajectoryGraph>) {
  return <TrajectoryGraph {...props} />;
}
