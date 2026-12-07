import { Link } from 'react-router';
import { PageHeader, link } from '@/components/page';

export function NotFound() {
  return (
    <section>
      <PageHeader title="Page not found">
        Nothing lives at this address.{' '}
        <Link className={`${link} text-foreground underline`} to="/">
          Back to the monitor
        </Link>
      </PageHeader>
    </section>
  );
}
