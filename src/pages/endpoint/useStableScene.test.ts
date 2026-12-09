import { renderHook } from '@testing-library/react';
import { EmbeddedScene, SceneFlexLayout } from '@grafana/scenes';
import { useStableScene } from './useStableScene';

const newScene = () => new EmbeddedScene({ body: new SceneFlexLayout({ children: [] }) });

describe('useStableScene', () => {
  it('builds once per identity and puts every later input into the same scene', () => {
    const build = jest.fn((_: number) => newScene());
    const update = jest.fn();
    const { result, rerender } = renderHook(({ id, input }) => useStableScene(id, input, build, update), {
      initialProps: { id: 'a' as string | null, input: 1 as number | undefined },
    });
    const first = result.current;
    expect(first).not.toBeNull();
    rerender({ id: 'a', input: 2 });
    rerender({ id: 'a', input: 3 });
    expect(result.current).toBe(first);
    expect(build).toHaveBeenCalledTimes(1);
    expect(update).toHaveBeenLastCalledWith(first, 3);

    // Another page (identity) gets its own scene; no input, no scene.
    rerender({ id: 'b', input: 3 });
    expect(result.current).not.toBe(first);
    expect(build).toHaveBeenCalledTimes(2);
    rerender({ id: 'b', input: undefined });
    expect(result.current).toBeNull();
  });
});
