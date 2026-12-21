import { useState, type FormEvent } from 'react'
import { api } from '../api/client'
import { Button, Dialog, TextField } from '../ui'
import { useSession } from './session'
import { ActionError } from './states'
import { useAction } from './useQuery'

/**
 * An account created by an email link starts with no display name. Ask for one after the
 * first sign-in. It can be skipped; the header then shows the email address.
 */
export function NamePrompt() {
  const { user, setMe } = useSession()
  const [skipped, setSkipped] = useState(false)
  const [name, setName] = useState('')
  const save = useAction(async () => setMe(await api.updateMe({ displayName: name.trim() })))
  const open = !!user && !user.displayName && !skipped
  // Not rendered at all when there is nothing to ask, so no hidden form sits in the page.
  if (!open) return null
  return (
    <Dialog open={open} onClose={() => setSkipped(true)} title="What should we call you?" subtitle="Your account is ready. Add a display name; you can change it later in account settings.">
      <form
        className="stack"
        onSubmit={(e: FormEvent) => {
          e.preventDefault()
          if (name.trim()) void save.run()
        }}
      >
        <TextField label="Display name" name="displayName" autoComplete="nickname" value={name} onChange={setName} autoFocus required />
        <ActionError error={save.error} />
        <div className="row end">
          <Button label="Not now" onClick={() => setSkipped(true)} />
          <Button label="Save" variant="primary" type="submit" loading={save.pending} disabled={!name.trim()} />
        </div>
      </form>
    </Dialog>
  )
}
