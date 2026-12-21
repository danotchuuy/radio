import { useTitle } from '../app/states'
import { Button, EmptyState } from '../ui'

export function NotFound() {
  useTitle('Not found')
  return <EmptyState title="Page not found" description="The address may be mistyped, or the page may have moved." actions={<Button label="Browse music" variant="primary" href="/browse" />} />
}
