import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { ProfileRequestButton, TracePointMenu } from './ProfileActions';
import { openRequestProfile } from './requestProfileTarget';
import { openTraceDrawer } from '../TraceDrawer/traceLinks';

jest.mock('./requestProfileTarget', () => ({ openRequestProfile: jest.fn() }));
jest.mock('../TraceDrawer/traceLinks', () => ({ openTraceDrawer: jest.fn() }));
jest.mock('./profileTypes', () => ({ usePyroscopeUid: () => 'pyro' }));

const TRACE = '4bf92f3577b34da6a3ce929d0e0e4736';

describe('ProfileRequestButton', () => {
  it('opens the profile without also opening the row', () => {
    const rowClick = jest.fn();
    render(
      <table>
        <tbody>
          <tr onClick={rowClick}>
            <td>
              <ProfileRequestButton traceId={TRACE} spanId="00f067aa0ba902b7" />
            </td>
          </tr>
        </tbody>
      </table>
    );
    fireEvent.click(screen.getByRole('button', { name: /profile/i }));
    expect(openRequestProfile).toHaveBeenCalledWith(TRACE, '00f067aa0ba902b7');
    expect(rowClick).not.toHaveBeenCalled();
  });
});

describe('TracePointMenu', () => {
  it('offers the trace and the profile', () => {
    const onClose = jest.fn();
    render(<TracePointMenu x={10} y={10} traceId={TRACE} spanId="ab" onClose={onClose} />);
    fireEvent.click(screen.getByText('Profile'));
    expect(openRequestProfile).toHaveBeenCalledWith(TRACE, 'ab');
    fireEvent.click(screen.getByText('Open trace'));
    expect(openTraceDrawer).toHaveBeenCalledWith(TRACE, 'ab');
    expect(onClose).toHaveBeenCalled();
  });
});
