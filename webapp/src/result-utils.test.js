import { describe, expect, it } from 'vitest';
import { resultToCSV, resultToJSON } from './result-utils.js';

const result = {
  columns: ['name', 'note', 'details'],
  rows: [['Alice', 'hello, world', { active: true }], ['Bob', 'line\nbreak', null]],
  offset: 0,
  limit: 100,
  totalRows: 2,
  hasMore: false,
  serverLimit: 1000,
};

describe('query result exports', () => {
  it('exports a stable JSON envelope with pagination metadata', () => {
    expect(JSON.parse(resultToJSON(result))).toEqual({
      columns: result.columns,
      rows: result.rows,
      graph: { nodes: [], relationships: [] },
      offset: 0,
      limit: 100,
      totalRows: 2,
      hasMore: false,
      canPage: true,
      serverLimit: 1000,
      truncated: false,
      mutated: false,
    });
  });

  it('escapes CSV fields and serializes structured values', () => {
    expect(resultToCSV(result)).toBe('name,note,details\r\nAlice,"hello, world","{""active"":true}"\r\nBob,"line\nbreak",\r\n');
  });
});
