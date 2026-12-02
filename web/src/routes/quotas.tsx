import { Link } from "react-router"
import { errorOf, query } from "@/api/client"
import type { components } from "@/api/schema"
import { EmptyState } from "@/components/empty-state"
import { PageHeader } from "@/components/page-header"
import { QuotaCard } from "@/components/quotas/quota-card"
import { isSubscription } from "@/components/quotas/quota-kind"
import { AGENT_READS_TEXT } from "@/components/machines/enroll-commands"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Terrain } from "@/components/ui/hairline"
import { useMe } from "@/hooks/use-me"

const CONTAINER = "mx-auto w-full max-w-6xl px-4 sm:px-6"

function QuotasSkeleton() {
  return (
    <div className={`${CONTAINER} space-y-10 py-6`} aria-hidden>
      <section className="space-y-3">
        <Skeleton className="h-4 w-44" />
        <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
          {Array.from({ length: 3 }, (_, i) => (
            <Skeleton key={i} className="h-64" />
          ))}
        </div>
      </section>
      <section className="space-y-3">
        <Skeleton className="h-4 w-32" />
        <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
          {Array.from({ length: 3 }, (_, i) => (
            <Skeleton key={i} className="h-64" />
          ))}
        </div>
      </section>
    </div>
  )
}

function ErrorLine({ error }: { error: unknown }) {
  return (
    <p role="alert" className="text-sm text-destructive">
      {errorOf(error)?.error.message ?? "Could not load this section."}
    </p>
  )
}

function QuotaSection({
  id,
  title,
  description,
  quotas,
  canEdit,
}: {
  id: string
  title: string
  description: string
  quotas: components["schemas"]["AccountQuota"][]
  canEdit: boolean
}) {
  if (quotas.length === 0) return null
  return (
    <section aria-labelledby={`${id}-heading`} className="space-y-3">
      <div>
        <h2 id={`${id}-heading`} className="text-sm font-medium">
          {title}
        </h2>
        <p className="text-sm text-muted-foreground">{description}</p>
      </div>
      <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
        {quotas.map((quota) => (
          <QuotaCard key={quota.account.id} quota={quota} canEdit={canEdit} />
        ))}
      </div>
    </section>
  )
}

// One card per account in the API's urgency order, then renewals for the next
// 30 days (the Overview already leads with this week's renewals).
export default function Quotas() {
  const { canEdit } = useMe()
  const quotas = query.useQuery("get", "/api/quotas", undefined, { refetchInterval: 60_000 })
  const machines = query.useQuery("get", "/api/machines")
  const noMachines = machines.isSuccess && machines.data.length === 0

  if (quotas.isPending) return <QuotasSkeleton />

  if (quotas.isError) return <ErrorLine error={quotas.error} />
  const noAccounts = quotas.data.length === 0

  return (
    <>
      <PageHeader title="Quotas" description="Latest usage windows and API measurements by account." />
      <div className={`${CONTAINER} space-y-10 py-6`}>
        {noAccounts ? (
          <div>
            <EmptyState
              figure={<Terrain play />}
              title="No accounts yet"
              description={
                noMachines
                  ? AGENT_READS_TEXT
                  : "Confirm a shared account or add a reporting credential in Accounts."
              }
            />
            <div className="flex justify-center">
              {noMachines && canEdit ? (
                <Button asChild variant="outline" size="sm">
                  <Link to="/machines">Pair a device</Link>
                </Button>
              ) : (
                <Button asChild>
                  <Link to="/accounts">Go to accounts</Link>
                </Button>
              )}
            </div>
          </div>
        ) : (
          <>
            <QuotaSection
              id="subscriptions"
              title="Subscriptions"
              description="Plans with limits that reset."
              quotas={quotas.data.filter(isSubscription)}
              canEdit={canEdit}
            />
            <QuotaSection
              id="credits"
              title="Business APIs"
              description="Provider-reported key usage, spend limits and wallets."
              quotas={quotas.data.filter((q) => !isSubscription(q))}
              canEdit={canEdit}
            />


          </>
        )}
      </div>
    </>
  )
}
