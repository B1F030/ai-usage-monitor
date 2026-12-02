import { useState, type FormEvent } from "react"
import type { components } from "@/api/schema"
import { query, queryClient } from "@/api/client"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { ErrorLine, SectionCard } from "./section"

type Account = components["schemas"]["Account"]
const creditKey = "openai_org_credit_snapshot"
const usdPattern = /^\d+(?:\.\d{1,2})?$/

function cents(value: string): number {
  const [dollars, decimal = ""] = value.split(".")
  return Number(dollars) * 100 + Number(decimal.padEnd(2, "0"))
}

export function OpenAIMonitor({ account, canEdit }: { account: Account; canEdit: boolean }) {
  const config = account.config
  const [project, setProject] = useState(config.project_id ?? "")
  const [budget, setBudget] = useState(config.monthly_key_budget_usd ?? "")
  const [balance, setBalance] = useState("")
  const [expires, setExpires] = useState("")
  const [saved, setSaved] = useState(false)
  const path = { accountId: account.id }
  const patch = query.useMutation("patch", "/api/accounts/{accountId}", {
    onSuccess: () => {
      setSaved(true)
      void queryClient.invalidateQueries({ queryKey: ["get", "/api/accounts/{accountId}"] })
      void queryClient.invalidateQueries({ queryKey: ["get", "/api/quotas"] })
    },
  })
  const declare = query.useMutation("post", "/api/accounts/{accountId}/meters")
  const record = query.useMutation("post", "/api/accounts/{accountId}/meters/{meterKey}/readings")
  const pending = declare.isPending || record.isPending
  const balanceCents = cents(balance)
  const validBalance = usdPattern.test(balance) && Number.isSafeInteger(balanceCents)
  const expiry = expires === "" ? null : new Date(expires)
  const validExpiry = expiry === null || Number.isFinite(expiry.valueOf())
  const validBudget = budget === "" || (usdPattern.test(budget) && cents(budget) > 0 && cents(budget) <= 100_000_000)
  const changed = project.trim() !== (config.project_id ?? "") || budget.trim() !== (config.monthly_key_budget_usd ?? "")

  function saveSettings(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    setSaved(false)
    patch.mutate({ params: { path }, body: {
      config: { ...config, project_id: project.trim(), monthly_key_budget_usd: budget.trim() },
    } })
  }

  async function saveBalance(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!validBalance || !validExpiry) return
    setSaved(false)
    try {
      await declare.mutateAsync({
        params: { path },
        body: {
          key: creditKey, label: "Organization credit balance · recorded",
          unit: "currency", unit_currency: "USD", reset_kind: "fixed", supplemental: true,
        },
      })
      await record.mutateAsync({
        params: { path: { ...path, meterKey: creditKey } },
        body: { remaining: balanceCents, resets_at: expiry?.toISOString() ?? null },
      })
      setSaved(true)
      setBalance("")
      setExpires("")
    } catch {
      // The corresponding mutation displays its own error and can be retried.
    } finally {
      void queryClient.invalidateQueries({ queryKey: ["get", "/api/quotas"] })
      void queryClient.invalidateQueries({ queryKey: ["get", "/api/accounts/{accountId}/meters/{meterKey}/readings"] })
    }
  }

  if (config.api_key_id) {
    return (
      <SectionCard title="OpenAI key monitoring" description="Project key expiry comes from OpenAI. Remaining budget uses this key’s reported spend for the UTC month.">
        <form onSubmit={saveSettings} className="grid max-w-lg gap-4">
          <p className="text-sm text-muted-foreground">Key ID <code>{config.api_key_id}</code></p>
          <div className="grid gap-2">
            <Label htmlFor="openai-project">Project ID</Label>
            <Input id="openai-project" readOnly={!canEdit || !!config.project_id} value={project} onChange={(event) => { setSaved(false); setProject(event.target.value) }} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="openai-budget">Monthly key budget (USD)</Label>
            <Input id="openai-budget" readOnly={!canEdit} inputMode="decimal" value={budget} onChange={(event) => { setSaved(false); setBudget(event.target.value) }} />
          </div>
          {patch.isError ? <ErrorLine error={patch.error} fallback="Could not update monitoring." /> : null}
          {saved ? <p role="status" className="text-sm text-muted-foreground">Saved. Changes apply on the next sync.</p> : null}
          {canEdit ? <Button type="submit" className="justify-self-start" disabled={!changed || !validBudget || patch.isPending}>Save monitoring settings</Button> : null}
        </form>
      </SectionCard>
    )
  }

  return (
    <SectionCard title="Organization credit snapshot" description="Record the shared prepaid or grant balance and its next credit expiry as shown in OpenAI Billing.">
      {canEdit ? (
        <form onSubmit={saveBalance} className="grid max-w-lg gap-4">
          <div className="grid gap-2">
            <Label htmlFor="openai-credit-usd">Current organization credit (USD)</Label>
            <Input id="openai-credit-usd" inputMode="decimal" required value={balance} onChange={(event) => { setSaved(false); setBalance(event.target.value) }} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="openai-credit-expiry">Next credit expiry (local time, optional)</Label>
            <Input id="openai-credit-expiry" type="datetime-local" value={expires} onChange={(event) => { setSaved(false); setExpires(event.target.value) }} />
          </div>
          {declare.isError || record.isError ? <ErrorLine error={record.error ?? declare.error} fallback="Could not record the balance." /> : null}
          {saved ? <p role="status" className="text-sm text-muted-foreground">Balance and observation time recorded.</p> : null}
          <Button type="submit" className="justify-self-start" disabled={!validBalance || !validExpiry || pending}>Record balance</Button>
        </form>
      ) : (
        <p className="text-sm text-muted-foreground">See the latest recorded observation under Meters.</p>
      )}
    </SectionCard>
  )
}
