import { Card, CardContent } from '@/components/ui/card';
import { Muted, PageHeader } from '@/components/page';

// The IAM screens' routes and page codes exist from M4.2, so the menu and
// the page checks can be built and tested; each screen arrives in its own
// task (M4.3 users, M4.4 groups and roles, M4.5 audit and the catalog).
// Until then the route shows what's coming, and calls nothing.
export function IAMPlaceholder({ title, what }: { title: string; what: string }) {
  return (
    <section className="max-w-xl">
      <PageHeader title={title} />
      <Card>
        <CardContent>
          <Muted>{what} This screen is being built (IAM M4). Until then, the IAM API Reference shows how to do it with the API.</Muted>
        </CardContent>
      </Card>
    </section>
  );
}
