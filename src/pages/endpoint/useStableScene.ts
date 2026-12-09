import { useEffect, useMemo } from 'react';
import { EmbeddedScene } from '@grafana/scenes';

/**
 * A scene built once per `identity` (the page and what it draws) from the input at hand, and
 * updated in place with every input after that, so a new answer or a new time range never
 * unmounts and remounts its charts. Null while there is no identity or no input. `update` must
 * be stable (a module function); `build` is read only when the identity changes.
 */
export function useStableScene<I>(
  identity: string | null,
  input: I | undefined,
  build: (input: I) => EmbeddedScene,
  update: (scene: EmbeddedScene, input: I) => void
): EmbeddedScene | null {
  const ready = identity !== null && input !== undefined;
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const scene = useMemo(() => (ready ? build(input as I) : null), [identity, ready]);
  useEffect(() => {
    if (scene && input !== undefined) {
      update(scene, input);
    }
  }, [scene, input, update]);
  return scene;
}
