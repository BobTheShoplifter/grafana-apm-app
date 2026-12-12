import React from 'react';
import { render, screen } from '@testing-library/react';
import { ScrollWideTables, scrollWideTables } from './ScrollWideTables';

/** The CSS rules emotion holds for a class, as text. */
function rulesFor(className: string): string {
  return Array.from(document.styleSheets)
    .flatMap((sheet) => Array.from(sheet.cssRules))
    .map((rule) => rule.cssText)
    .filter((text) => text.includes(`.${className}`))
    .join('\n');
}

// Any element with a table as a direct child, under the class, scrolls sideways.
const SCROLL_RULE = /:has\(>\s*table\)[^{]*\{[^}]*overflow-x:\s*auto/;

describe('ScrollWideTables', () => {
  it('makes the box right around a table scroll sideways', () => {
    expect(rulesFor(scrollWideTables)).toMatch(SCROLL_RULE);
  });

  it('renders its children in a wrapper that adds no box and carries the rule', () => {
    render(
      <ScrollWideTables>
        <div data-testid="box">
          <table>
            <tbody>
              <tr>
                <td>cell</td>
              </tr>
            </tbody>
          </table>
        </div>
      </ScrollWideTables>
    );
    expect(screen.getByText('cell')).toBeInTheDocument();
    const wrapper = screen.getByTestId('box').parentElement!;
    const rules = rulesFor(wrapper.className);
    expect(rules).toMatch(SCROLL_RULE);
    expect(rules).toMatch(/display:\s*contents/);
  });
});
