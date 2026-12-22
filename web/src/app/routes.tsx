import { lazy, Suspense } from 'react'
import { Navigate, Route, Routes, useLocation } from 'react-router'
import { Shell } from './Shell'
import { Loading, RequireAdmin, RequireArtist, RequireUser } from './states'
import { Browse } from '../pages/Browse'
import { ArtistPublic, ReleasePublic } from '../pages/Catalog'
import { AuthError, AuthLink, SignIn, Welcome } from '../pages/Auth'
import { NotFound } from '../pages/NotFound'
import { TrackPublic } from '../pages/Track'

// Screens most visitors never open are split out so the listening path stays small.
const Account = lazy(() => import('../pages/Account').then((m) => ({ default: m.Account })))
const Membership = lazy(() => import('../pages/Membership').then((m) => ({ default: m.Membership })))
const FeeReport = lazy(() => import('../pages/FeeReport').then((m) => ({ default: m.FeeReport })))
const BecomeArtist = lazy(() => import('../pages/artist/Become').then((m) => ({ default: m.BecomeArtist })))
const ArtistDashboard = lazy(() => import('../pages/artist/Dashboard').then((m) => ({ default: m.ArtistDashboardPage })))
const ArtistProfile = lazy(() => import('../pages/artist/Profile').then((m) => ({ default: m.ArtistProfilePage })))
const ArtistReleases = lazy(() => import('../pages/artist/Releases').then((m) => ({ default: m.ArtistReleases })))
const ArtistRelease = lazy(() => import('../pages/artist/ReleaseEdit').then((m) => ({ default: m.ReleaseEdit })))
const ArtistPayouts = lazy(() => import('../pages/artist/Payouts').then((m) => ({ default: m.ArtistPayouts })))
const ArtistAccess = lazy(() => import('../pages/artist/Access').then((m) => ({ default: m.ArtistAccess })))
const Redeem = lazy(() => import('../pages/Redeem').then((m) => ({ default: m.Redeem })))
const ArtistTakedowns = lazy(() => import('../pages/artist/Takedowns').then((m) => ({ default: m.ArtistTakedowns })))
const AdminLayout = lazy(() => import('../pages/admin/Admin').then((m) => ({ default: m.AdminLayout })))
const AdminReview = lazy(() => import('../pages/admin/Review').then((m) => ({ default: m.AdminReview })))
const AdminNewArtists = lazy(() => import('../pages/admin/Review').then((m) => ({ default: m.AdminNewArtists })))
const AdminTakedowns = lazy(() => import('../pages/admin/Admin').then((m) => ({ default: m.AdminTakedowns })))
const AdminDuplicates = lazy(() => import('../pages/admin/Admin').then((m) => ({ default: m.AdminDuplicates })))
const AdminFlags = lazy(() => import('../pages/admin/Admin').then((m) => ({ default: m.AdminFlags })))
const AdminMonths = lazy(() => import('../pages/admin/Admin').then((m) => ({ default: m.AdminMonths })))
const AdminPayouts = lazy(() => import('../pages/admin/Admin').then((m) => ({ default: m.AdminPayouts })))
const AdminAudit = lazy(() => import('../pages/admin/Admin').then((m) => ({ default: m.AdminAudit })))
const AdminUploadLimits = lazy(() => import('../pages/admin/Admin').then((m) => ({ default: m.AdminUploadLimits })))
const AdminStations = lazy(() => import('../pages/admin/Admin').then((m) => ({ default: m.AdminStations })))
const Library = lazy(() => import('../pages/Library').then((m) => ({ default: m.Library })))
const PlaylistPage = lazy(() => import('../pages/Library').then((m) => ({ default: m.PlaylistPage })))
const Legal = lazy(() => import('../legal/Legal').then((m) => ({ default: m.Legal })))

/** There is no separate sign-up: the first sign-in creates the account. */
function ToSignIn() {
  const { search } = useLocation()
  return <Navigate to={`/login${search}`} replace />
}

export function AppRoutes() {
  return (
    <Shell>
      <Suspense fallback={<Loading />}>
        <Routes>
          <Route path="/" element={<Browse />} />
          <Route path="/browse" element={<Browse />} />
          <Route path="/artists/:slug" element={<ArtistPublic />} />
          <Route path="/releases/:id" element={<ReleasePublic />} />
          <Route path="/tracks/:id" element={<TrackPublic />} />
          <Route path="/login" element={<SignIn />} />
          <Route path="/signup" element={<ToSignIn />} />
          <Route path="/auth/link" element={<AuthLink />} />
          <Route path="/auth/error" element={<AuthError />} />
          <Route path="/auth/welcome" element={<Welcome />} />
          <Route path="/library" element={<RequireUser><Library /></RequireUser>} />
          <Route path="/library/playlists/:id" element={<RequireUser><PlaylistPage /></RequireUser>} />
          <Route path="/account" element={<RequireUser><Account /></RequireUser>} />
          <Route path="/membership" element={<Membership />} />
          <Route path="/membership/subscription" element={<RequireUser><FeeReport /></RequireUser>} />
          <Route path="/membership/fee" element={<Navigate to="/membership/subscription" replace />} />
          <Route path="/artist/start" element={<RequireUser><BecomeArtist /></RequireUser>} />
          <Route path="/artist" element={<RequireArtist><ArtistDashboard /></RequireArtist>} />
          <Route path="/artist/profile" element={<RequireArtist><ArtistProfile /></RequireArtist>} />
          <Route path="/artist/releases" element={<RequireArtist><ArtistReleases /></RequireArtist>} />
          <Route path="/artist/releases/:id" element={<RequireArtist><ArtistRelease /></RequireArtist>} />
          <Route path="/artist/payouts" element={<RequireArtist><ArtistPayouts /></RequireArtist>} />
          <Route path="/artist/access" element={<RequireArtist><ArtistAccess /></RequireArtist>} />
          <Route path="/redeem" element={<Redeem />} />
          <Route path="/artist/takedowns" element={<RequireArtist><ArtistTakedowns /></RequireArtist>} />
          <Route path="/admin" element={<RequireAdmin><AdminLayout /></RequireAdmin>}>
            <Route index element={<AdminReview />} />
            <Route path="takedowns" element={<AdminTakedowns />} />
            <Route path="duplicates" element={<AdminDuplicates />} />
            <Route path="flags" element={<AdminFlags />} />
            <Route path="months" element={<AdminMonths />} />
            <Route path="payouts" element={<AdminPayouts />} />
            <Route path="new-artists" element={<AdminNewArtists />} />
            <Route path="limits" element={<AdminUploadLimits />} />
            <Route path="audit" element={<AdminAudit />} />
            <Route path="stations" element={<AdminStations />} />
          </Route>
          <Route path="/legal/:doc" element={<Legal />} />
          <Route path="*" element={<NotFound />} />
        </Routes>
      </Suspense>
    </Shell>
  )
}
