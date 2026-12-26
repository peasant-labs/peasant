import { describe, expect, it } from 'vitest';
import { GRAPH } from '@/app/map/lib/test-fixtures';
import { adaptCodeMap } from './map';

describe('adaptCodeMap', () => {
  it('leaves out the line count of a node whose lines were not read, and keeps the others', () => {
    const [unread, ...rest] = GRAPH.nodes;
    const { nodes } = adaptCodeMap({ ...GRAPH, nodes: [{ ...unread, loc: 0 }, ...rest] });
    expect(nodes.map((node) => node.loc)).toEqual([undefined, ...rest.map((node) => node.loc)]);
    expect(rest.some((node) => node.loc > 0)).toBe(true);
  });
});
