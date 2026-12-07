import { errorText } from './errorText';

describe('errorText', () => {
  it('reads the message of an Error', () => {
    expect(errorText(new Error('boom'))).toBe('boom');
  });

  it('reads a fetch error object instead of printing [object Object]', () => {
    expect(errorText({ status: 500, data: 'querying profiles failed\n' })).toBe('querying profiles failed');
    expect(errorText({ status: 400, data: { message: 'to must be after from' } })).toBe('to must be after from');
    expect(errorText({ status: 400, data: { error: 'invalid profileType' } })).toBe('invalid profileType');
    expect(errorText({ status: 502, statusText: 'Bad Gateway', data: {} })).toBe('Bad Gateway');
    expect(errorText({ status: 504, data: {} })).toBe('HTTP 504');
    expect(errorText({})).toBe('unknown error');
  });

  it('prints other values as they are', () => {
    expect(errorText('timeout')).toBe('timeout');
    expect(errorText(undefined)).toBe('undefined');
  });
});
