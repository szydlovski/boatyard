import { useEffect } from "react";
import { createBrowserRouter, Navigate, RouterProvider } from "react-router";
import { Shell } from "./shell";
import { UpdatingScreen } from "./updating";
import { start } from "./start";
import { Overview } from "./pages/overview";
import { Projects } from "./pages/projects";
import { Later } from "./pages/later";
import { Crash } from "./crash";
import { SkelPage } from "./loading";
import { loadPartsWhenIdle, part } from "./part";

// The first page needs little of the panel; each of these is a file of its
// own, fetched ahead once the browser has nothing else to do.
const ProjectPage = part(() => import("./pages/project"), "ProjectPage", <SkelPage tabs={4} />);
const ServicePage = part(() => import("./pages/service"), "ServicePage", <SkelPage tabs={6} />);
const Deployments = part(() => import("./pages/deployments"), "Deployments");
const Backups = part(() => import("./pages/backups"), "Backups");
const DropPage = part(() => import("./pages/drop"), "DropPage");
const ServerPage = part(() => import("./pages/server"), "ServerPage");
const UpdatePage = part(() => import("./pages/update"), "UpdatePage");
const VersionsPage = part(() => import("./pages/update"), "VersionsPage");
const Settings = part(() => import("./pages/settings"), "Settings", <SkelPage tabs={6} />);
const GitHubCallback = part(() => import("./pages/settings"), "GitHubCallback");
const Consent = part(() => import("./pages/consent"), "Consent");

// PreviewSignin finishes a preview visitor's sign-in: once signed in to the
// panel, the daemon hands the preview a one-time code and sends them back.
function PreviewSignin() {
  useEffect(() => { window.location.replace("/api/v1/previews/signin" + window.location.search); }, []);
  return null;
}

function Moved({ to }: { to: string }) {
  return <Navigate to={to + window.location.search} replace />;
}

const router = createBrowserRouter([
  { path: "/oauth/authorize", element: <Consent />, errorElement: <Crash /> },
  { path: "/preview-signin", element: <PreviewSignin />, errorElement: <Crash /> },
  {
    element: <Shell />,
    errorElement: <Crash />,
    children: [{ errorElement: <Crash />, children: [
      { path: "/", element: <Overview /> },
      { path: "/projects", element: <Projects /> },
      { path: "/p/:project", element: <ProjectPage /> },
      { path: "/p/:project/:env", element: <ProjectPage /> },
      { path: "/p/:project/:env/:service", element: <ServicePage /> },
      { path: "/p/:project/:env/:service/:tab", element: <ServicePage /> },
      { path: "/activity", element: <Deployments /> },
      { path: "/backups", element: <Backups /> },
      { path: "/drop", element: <DropPage /> },
      // Views that moved: old links and bookmarks still land somewhere useful.
      { path: "/deployments", element: <Moved to="/activity" /> },
      { path: "/domains", element: <Moved to="/settings/domains" /> },
      { path: "/agents", element: <Moved to="/settings/access" /> },
      { path: "/databases", element: <Moved to="/projects" /> },
      { path: "/servers/:id", element: <ServerPage /> },
      { path: "/update", element: <UpdatePage /> },
      { path: "/update/versions", element: <VersionsPage /> },
      { path: "/settings", element: <Settings /> },
      { path: "/settings/:section", element: <Settings /> },
      { path: "/settings/github/callback", element: <GitHubCallback /> },
      { path: "*", element: <Later view="404" /> },
    ] }],
  },
]);

loadPartsWhenIdle();
start(<RouterProvider router={router} />, <UpdatingScreen />);
