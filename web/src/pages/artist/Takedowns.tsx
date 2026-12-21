import { useState, type FormEvent } from 'react'
import { api } from '../../api/client'
import type { Takedown, TakedownStatus } from '../../api/types'
import { useSite } from '../../app/site'
import { ActionError, Page, QueryView } from '../../app/states'
import { useAction, useQuery } from '../../app/useQuery'
import { formatDateTime } from '../../lib/format'
import { Badge, Button, Checkbox, Dialog, EmptyState, Link, TextArea, type Tone } from '../../ui'
import { ArtistNav } from './common'

export const TAKEDOWN: Record<TakedownStatus, { label: string; tone: Tone }> = {
  received: { label: 'Received, under review', tone: 'info' },
  removed: { label: 'Track removed', tone: 'error' },
  rejected: { label: 'Notice rejected', tone: 'success' },
  counter_noticed: { label: 'Counter-notice sent', tone: 'warning' },
  restored: { label: 'Track restored', tone: 'success' },
}

function CounterNotice({ takedown, onClose, onSent }: { takedown: Takedown; onClose: () => void; onSent: (t: Takedown) => void }) {
  const site = useSite()
  const [text, setText] = useState('')
  const [sworn, setSworn] = useState(false)
  const [tried, setTried] = useState(false)
  const send = useAction(async () => {
    onSent(await api.counterNotice(takedown.id, text.trim()))
    onClose()
  })
  return (
    <Dialog open onClose={onClose} title="Send a counter-notice" subtitle={`About “${takedown.track.title}”`} width={600}>
      <form
        className="stack"
        noValidate
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          setTried(true)
          if (text.trim().length >= 20 && sworn) void send.run()
        }}
      >
        <p className="muted" style={{ margin: 0 }}>
          Use this only if you believe the track was removed by mistake or misidentification. Your statement is passed to the person who sent the
          notice. Read the <Link to="/legal/copyright">copyright policy</Link> first; a false statement can have legal consequences.
        </p>
        <TextArea
          label="Your statement"
          value={text}
          onChange={setText}
          rows={8}
          required
          description="Explain why you have the right to publish this track. Include your full name, address and phone number."
          error={tried && text.trim().length < 20 ? 'Write your statement (at least a sentence or two).' : null}
        />
        <Checkbox
          label={`I state, under penalty of perjury, that I believe in good faith the track was removed by mistake or misidentification, and I agree that ${site.legalEntityName} may pass this statement to the claimant`}
          checked={sworn}
          onChange={setSworn}
          error={tried && !sworn ? 'Tick this box to send the counter-notice.' : null}
          required
        />
        <ActionError error={send.error} />
        <div className="row end">
          <Button label="Cancel" onClick={onClose} />
          <Button label="Send counter-notice" variant="primary" type="submit" loading={send.pending} />
        </div>
      </form>
    </Dialog>
  )
}

export function ArtistTakedowns() {
  const q = useQuery('my-takedowns', (signal) => api.myTakedowns({ limit: 100 }, signal))
  const [answering, setAnswering] = useState<Takedown | null>(null)
  return (
    <Page title="Takedowns" intro="Copyright notices received about your tracks, and what happened to them.">
      <ArtistNav />
      <QueryView query={q}>
        {(data) =>
          data.items.length ? (
            <ul className="list-plain">
              {data.items.map((t) => (
                <li key={t.id} className="item-card">
                  <div className="row between">
                    <strong>{t.track.title}</strong>
                    <Badge tone={TAKEDOWN[t.status]?.tone ?? 'neutral'}>{TAKEDOWN[t.status]?.label ?? t.status}</Badge>
                  </div>
                  <dl className="kv">
                    <dt>Received</dt>
                    <dd>{formatDateTime(t.receivedAt)}</dd>
                    <dt>From</dt>
                    <dd>{t.claimantName}</dd>
                    <dt>Notice</dt>
                    <dd><p className="pre">{t.noticeText}</p></dd>
                    {t.actionNote ? (<><dt>Our note</dt><dd>{t.actionNote}</dd></>) : null}
                    {t.counterNotice ? (<><dt>Your counter-notice</dt><dd><p className="pre">{t.counterNotice}</p></dd></>) : null}
                  </dl>
                  {t.status === 'removed' && !t.counterNotice ? (
                    <div className="row">
                      <Button label={`Send a counter-notice about ${t.track.title}`} onClick={() => setAnswering(t)} />
                    </div>
                  ) : null}
                </li>
              ))}
            </ul>
          ) : (
            <EmptyState compact title="No takedown notices" description="Nobody has sent a copyright notice about your tracks." />
          )
        }
      </QueryView>
      {answering ? <CounterNotice takedown={answering} onClose={() => setAnswering(null)} onSent={(t) => q.setData((d) => (d ? { ...d, items: d.items.map((x) => (x.id === t.id ? t : x)) } : d))} /> : null}
    </Page>
  )
}
