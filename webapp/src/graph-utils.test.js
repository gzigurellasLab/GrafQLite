import { describe, expect, it } from 'vitest';
import { focusedNodes, isWriteQuery, mergeGraphs, nodeTitle } from './graph-utils.js';

describe('graph utilities', () => {
  it('chooses a useful display title', () => {
    expect(nodeTitle({ id: 1, labels: ['Person'], properties: { name: 'Alice' } })).toBe('Alice');
    expect(nodeTitle({ id: 2, labels: ['Movie'], properties: { title: 'Dune' } })).toBe('Dune');
    expect(nodeTitle({ id: 3, labels: ['Company'], properties: {} })).toBe('Company');
    expect(nodeTitle({ id: 4, labels: [], properties: {} })).toBe('Node 4');
  });

  it('merges nodes and relationships by stable IDs', () => {
    const merged = mergeGraphs(
      { nodes: [{ id: 1, value: 'old' }], relationships: [{ id: 7, type: 'KNOWS' }] },
      { nodes: [{ id: 1, value: 'new' }, { id: 2 }], relationships: [{ id: 8, type: 'LIKES' }] },
    );
    expect(merged).toEqual({
      nodes: [{ id: 1, value: 'new' }, { id: 2 }],
      relationships: [{ id: 7, type: 'KNOWS' }, { id: 8, type: 'LIKES' }],
    });
  });

  it('keeps a bounded neighborhood around the selected node', () => {
    const graph = {
      nodes: Array.from({ length: 5 }, (_, id) => ({ id })),
      relationships: [{ id: 1, start: 2, end: 3 }, { id: 2, start: 3, end: 4 }],
    };
    expect(focusedNodes(graph, { kind: 'node', id: '3' }, 3).map((node) => node.id)).toEqual([2, 3, 4]);
  });

  it('distinguishes read and write queries for read-only mode', () => {
    expect(isWriteQuery('MATCH (n) RETURN n')).toBe(false);
    expect(isWriteQuery('MATCH (n) SET n.seen = true RETURN n')).toBe(true);
    expect(isWriteQuery('MATCH (n) RETURN "CREATE is a label"')).toBe(false);
    expect(isWriteQuery('/* CREATE */ MATCH (n) RETURN n')).toBe(false);
    expect(isWriteQuery('CALL db.create.setNodeVectorProperty(1, "embedding", [0.1])')).toBe(true);
  });
});
