import { readableRuleText } from './ruleText';

describe('readableRuleText', () => {
  it('turns Go templates into named placeholders', () => {
    expect(
      readableRuleText(
        'services: {{ $value | humanizePercentage }} of requests fail in {{ $labels.service_namespace }}'
      )
    ).toBe('services: ‹value› of requests fail in ‹service_namespace›');
    expect(readableRuleText('p95 {{- $value | humanizeDuration -}} on {{ index $labels "k8s.pod.name" }}')).toBe(
      'p95 ‹value› on ‹k8s.pod.name›'
    );
    expect(readableRuleText('{{ if gt $value 1.0 }}high{{ end }}')).toBe('…high…');
  });

  it('leaves plain text alone', () => {
    expect(readableRuleText('Error rate above 5% for 10m')).toBe('Error rate above 5% for 10m');
  });
});
