import type { ReactNode } from 'react'
import { useParams } from 'react-router'
import type { Site } from '../api/types'
import { useSite } from '../app/site'
import { useTitle } from '../app/states'
import { formatMoney } from '../lib/format'
import { Link, Notice } from '../ui'
import { NotFound } from '../pages/NotFound'
import { TakedownForm } from './TakedownForm'

// Every name, address and contact in these texts comes from GET /api/site. Nothing here names
// the site, its operator or its domain.
//
// THESE ARE PLACEHOLDER DRAFTS. They describe how the product behaves so that the screens can
// be built and tested. They are not legal advice and have not been reviewed by a lawyer; the
// design lists several points (songwriting royalties, the copyright agent, the operating
// entity, tax) that a lawyer or accountant must settle before the site takes money.

type Doc = { title: string; body: (site: Site) => ReactNode }

const Mail = ({ to }: { to: string }) => (to ? <a href={`mailto:${to}`}>{to}</a> : <>[contact address to be set]</>)

const terms: Doc = {
  title: 'Terms for members',
  body: (s) => (
    <>
      <p>
        These terms are an agreement between you and {s.legalEntityName} (“we”), which runs {s.name} at {s.baseUrl}. By creating an account or
        using {s.name} you accept them.
      </p>
      <h2>Who can use {s.name}</h2>
      <p>You must be at least {s.minimumAge} years old. If you are under the age of majority where you live, a parent or guardian must agree to these terms for you.</p>
      <h2>Your account</h2>
      <p>
        Your account is tied to one email address that you have shown is yours. There are no passwords: you sign in with a link we email you, or
        with another sign-in service where we offer one. Keep your email account secure, because whoever controls it can sign in here.
      </p>
      <h2>Membership and payment</h2>
      <p>
        A membership lets you stream all the music on {s.name}.
        {s.membershipPriceCents != null ? ` It costs ${formatMoney(s.membershipPriceCents, s.currency)} a month, ` : ' The price is shown before you pay and is '}
        charged in advance by our payment provider, and renews every month until you cancel. You can cancel at any time from the Membership
        page; you keep access until the end of the period you have paid for. If a renewal payment fails we may stop streaming until it succeeds.
      </p>
      <h2>Where your subscription goes</h2>
      <p>
        Each month, after card processing costs and our share, your subscription is divided among the artists you listened to, in proportion to the time
        you spent listening to each. If you listened to nobody in a month, that amount is divided among all artists according to listening
        across {s.name} that month. Your “Where my subscription went” page shows the result.
      </p>
      <h2>What you may not do</h2>
      <ul>
        <li>Copy, download, record or redistribute the music, or try to get around the measures that protect it.</li>
        <li>Play music automatically, or in any way meant to inflate listening figures or steer payments.</li>
        <li>Share your account, or use it for public or commercial performance.</li>
      </ul>
      <p>We may hold back payments connected to such activity and close accounts involved in it.</p>
      <h2>Ending your account</h2>
      <p>You can delete your account from Account settings. We may suspend or close an account that breaks these terms.</p>
      <h2>Changes, liability and law</h2>
      <p>
        [To be completed with a lawyer: changes to these terms and notice of them, disclaimers, limits of liability, governing law and how
        disputes are handled.]
      </p>
      <h2>Contact</h2>
      <p>
        {s.legalEntityName}, <Mail to={s.supportEmail} />.
      </p>
    </>
  ),
}

const uploadTerms: Doc = {
  title: 'Upload terms for artists',
  body: (s) => (
    <>
      <p>These terms apply when you upload music to {s.name}. They are an agreement between you and {s.legalEntityName} and add to the terms for members.</p>
      <h2>What you confirm</h2>
      <ul>
        <li>You own or control the sound recording of everything you upload.</li>
        <li>You own or control the song itself (the composition and lyrics), or you hold every permission needed for it to be streamed here.</li>
        <li>Nothing you upload infringes anyone’s rights or breaks the <Link to="/legal/content">content rules</Link>.</li>
      </ul>
      <h2>The licence you give us</h2>
      <p>
        You keep ownership of your music. You give {s.legalEntityName} a non-exclusive licence to store it, convert it into streaming formats,
        make short preview clips, and stream it to members and previews to visitors of {s.name}, together with your name, artwork and credits.
        The licence ends for a track when you delete it, apart from copies kept briefly in backups.
      </p>
      <h2>Songwriting royalties</h2>
      <p>
        [For a lawyer: a membership that lets people choose what they hear is interactive streaming. These terms need a direct licence for the
        composition from artists who wrote their own songs, and a rule for songs registered with a collecting society or written by others.]
      </p>
      <h2>How you are paid</h2>
      <p>
        Each member’s subscription, after card processing costs and our share, is divided among the artists that member listened to, by listening time. A
        play counts once a member has listened for at least 30 seconds. Payouts are made monthly through our payment provider to artists who
        have completed its identity checks; balances below the minimum payout carry forward. Refunds and chargebacks are deducted from later
        months.
      </p>
      <h2>Fake plays</h2>
      <p>
        Listening that we believe was arranged to steer money, by you or on your behalf, is not paid. Amounts under review are held until the
        review is finished. Repeated abuse leads to payouts being paused and the account being closed.
      </p>
      <h2>Protection of your music</h2>
      <p>
        Music is streamed in short encrypted pieces to signed-in members, which stops casual downloading. Nothing can stop a determined person
        from recording what they can hear, and we do not promise otherwise.
      </p>
      <h2>Copyright complaints</h2>
      <p>
        If we receive a valid notice about a track we remove it and tell you. You can answer with a counter-notice. Accounts that receive
        repeated valid notices are closed. See the <Link to="/legal/copyright">copyright policy</Link>.
      </p>
      <h2>Contact</h2>
      <p>
        {s.legalEntityName}, <Mail to={s.supportEmail} />.
      </p>
    </>
  ),
}

const privacy: Doc = {
  title: 'Privacy policy',
  body: (s) => (
    <>
      <p>This policy explains what {s.legalEntityName} collects when you use {s.name}, why, and what you can do about it.</p>
      <h2>What we collect</h2>
      <ul>
        <li><strong>Account details:</strong> your email address and display name, and which sign-in services you have linked.</li>
        <li><strong>Sessions:</strong> the devices you are signed in on, so that you can see and end them.</li>
        <li><strong>Listening history:</strong> which tracks you played, when and for how long. This is what divides your subscription among artists.</li>
        <li><strong>Payment status:</strong> whether your membership is active and when it renews. Card details are held by our payment provider and never reach us.</li>
        <li><strong>Artists:</strong> your page details and uploads. Identity, bank and tax details are collected and held by our payment provider.</li>
        <li><strong>Technical records:</strong> a scrambled form of your network address and basic device information, used to detect fake plays and abuse.</li>
      </ul>
      <h2>What artists can see</h2>
      <p>Artists see totals: plays, number of listeners, listening time and earnings. They do not see who listened.</p>
      <h2>Who we share it with</h2>
      <p>
        Companies that provide parts of the service on our behalf: payments, storage and delivery of audio, and sending email. [To be completed:
        the list of providers, where they process data, and the legal basis for each use.]
      </p>
      <h2>Cookies</h2>
      <p>We use one cookie, to keep you signed in. We do not use advertising or tracking cookies.</p>
      <h2>How long we keep it</h2>
      <p>
        Account details are kept until you delete your account. When you do, your personal data is removed and your membership is cancelled.
        Payment records are kept without personal details, because artists have been paid from them. [To be completed: retention periods for
        listening history and technical records.]
      </p>
      <h2>Your choices</h2>
      <p>
        You can change your display name and email address, end sessions and delete your account in Account settings. For anything else,
        including a copy of your data, write to <Mail to={s.supportEmail} />. [To be completed: rights under the laws that apply to our members.]
      </p>
      <h2>Children</h2>
      <p>{s.name} is not for anyone under {s.minimumAge}.</p>
    </>
  ),
}

const copyright: Doc = {
  title: 'Copyright and takedown policy',
  body: (s) => (
    <>
      <p>
        Artists upload their own music to {s.name} and confirm that they have the right to. If you believe something here infringes your
        copyright, tell us and we will act on it.
      </p>
      <h2>Sending a notice</h2>
      <p>
        Use the form below, or write to our copyright agent at <Mail to={s.copyrightEmail} />. [To be completed before launch: the registered
        agent’s name and postal address, as listed with the copyright office.]
      </p>
      <p>A notice needs to include:</p>
      <ul>
        <li>the track it is about;</li>
        <li>the work you say is infringed, and why you have the right to act for it;</li>
        <li>your name and a way to reach you;</li>
        <li>a statement that you believe in good faith the use is not authorised, that the notice is accurate, and, under penalty of perjury, that you are the owner or act for the owner.</li>
      </ul>
      <h2>What happens next</h2>
      <p>
        When a notice is valid we remove the track promptly and tell the artist, passing on your name and the text of your notice. The artist
        can send a counter-notice if they believe the removal was a mistake. If they do, we tell you, and the track may be restored unless you
        tell us you have started court action.
      </p>
      <h2>Repeat infringers</h2>
      <p>Accounts that receive repeated valid notices are closed and their music is removed.</p>
      <h2>Misuse</h2>
      <p>Knowingly sending a false notice or counter-notice can make you liable for damages.</p>
      <h2>Send a notice</h2>
      <TakedownForm />
    </>
  ),
}

const content: Doc = {
  title: 'Content rules',
  body: (s) => (
    <>
      <p>These rules apply to everything uploaded to {s.name}: audio, artwork, names, descriptions and links.</p>
      <h2>Not allowed</h2>
      <ul>
        <li>Anything you do not have the right to publish, including uncleared samples, covers without the needed licence, and other people’s recordings.</li>
        <li>Anything unlawful, or that promotes or incites violence or hatred against people.</li>
        <li>Sexual content involving minors, in any form. We report it.</li>
        <li>Pornographic artwork or audio. Explicit lyrics are allowed.</li>
        <li>Harassment, threats, or private information about other people.</li>
        <li>Deception: pretending to be another artist, misleading titles or credits, or uploads made to collect payments rather than to be listened to.</li>
        <li>Malware, or links to it.</li>
      </ul>
      <p>
        Our hosting, delivery and payment providers have their own rules, and ours are at least as strict. [To be completed after checking those
        rules.]
      </p>
      <h2>What we do</h2>
      <p>We may remove content that breaks these rules, pause payouts connected to it, and close accounts. We review uploads when someone complains or when our checks raise a concern.</p>
      <h2>Reporting</h2>
      <p>
        Report copyright problems through the <Link to="/legal/copyright">copyright policy</Link>. Report anything else to <Mail to={s.supportEmail} />.
      </p>
    </>
  ),
}

export const LEGAL_DOCS: Record<string, Doc> = { terms, 'upload-terms': uploadTerms, privacy, copyright, content }

export function Legal() {
  const { doc = '' } = useParams()
  const site = useSite()
  const d = Object.hasOwn(LEGAL_DOCS, doc) ? LEGAL_DOCS[doc] : undefined
  useTitle(d?.title)
  if (!d) return <NotFound />
  return (
    <article className="page">
      <header>
        <h1 className="page-title">{d.title}</h1>
        <p className="muted" style={{ margin: 0 }}>Version {site.termsVersion}</p>
      </header>
      <Notice tone="warning" title="Placeholder draft, not final">
        This text is a working draft that describes how the service behaves. It has not been reviewed by a lawyer and is not yet in force. Parts
        in [square brackets] are still to be written.
      </Notice>
      <div className="prose">{d.body(site)}</div>
    </article>
  )
}
