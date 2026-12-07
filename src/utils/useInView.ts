import { RefCallback, useCallback, useEffect, useState } from 'react';

/**
 * True once the element has come near the viewport, and true from then on. Heavy sections
 * low on a page use it to start their queries only when someone scrolls to them, so a page
 * view does not send every query at once. Without IntersectionObserver (tests, old
 * browsers) it is true at once.
 */
export function useInView<T extends Element = HTMLDivElement>(rootMargin = '400px'): [RefCallback<T>, boolean] {
  const supported = typeof IntersectionObserver !== 'undefined';
  const [visible, setVisible] = useState(!supported);
  const [el, setEl] = useState<T | null>(null);
  const ref = useCallback((node: T | null) => setEl(node), []);

  useEffect(() => {
    if (visible || !el || !supported) {
      return;
    }
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) {
          setVisible(true);
          io.disconnect();
        }
      },
      { rootMargin }
    );
    io.observe(el);
    return () => io.disconnect();
  }, [el, visible, supported, rootMargin]);

  return [ref, visible];
}
