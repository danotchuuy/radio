import type { UploadLink } from './types'

export type UploadHandle = { done: Promise<void>; abort: () => void }

/**
 * Sends a file straight to storage through a one-time upload link, reporting progress.
 * XMLHttpRequest is used because fetch cannot report upload progress.
 */
export function putFile(link: UploadLink, file: Blob, onProgress?: (fraction: number) => void): UploadHandle {
  const xhr = new XMLHttpRequest()
  const done = new Promise<void>((resolve, reject) => {
    xhr.open(link.method, link.uploadUrl)
    for (const [k, v] of Object.entries(link.headers ?? {})) xhr.setRequestHeader(k, v)
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) onProgress?.(e.loaded / e.total)
    }
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        onProgress?.(1)
        resolve()
      } else reject(new Error(`The upload was refused (${xhr.status}). Request a new link and try again.`))
    }
    xhr.onerror = () => reject(new Error('The upload failed. Check your connection and try again.'))
    xhr.onabort = () => reject(new DOMException('Upload cancelled', 'AbortError'))
    xhr.send(file)
  })
  return { done, abort: () => xhr.abort() }
}
