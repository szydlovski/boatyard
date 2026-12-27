import { createBrowserRouter, Link, RouterProvider } from "react-router";
import { start } from "../start";
import "./bridge.css";
import { UpdatingScreen } from "../updating";
import { Crash } from "../crash";
import { Crumbs, Empty } from "../ui";
import { Shell } from "./shell";
import { OverviewPage } from "./overview";
import { InstancePage } from "./instance";
import { ServicesPage } from "./services";
import { AlertsPage } from "./alerts";
import { SettingsPage } from "./settings";

const nothing = <><div className="topbar"><Crumbs items={[{ label: "Not found" }]} /></div><Empty title="Nothing here" action={<Link to="/">Go to the overview</Link>}>This page does not exist.</Empty></>;

start(<RouterProvider router={createBrowserRouter([{
  element: <Shell />, errorElement: <Crash />,
  children: [{ errorElement: <Crash />, children: [
    { path: "/", element: <OverviewPage /> },
    { path: "/instances/:id", element: <InstancePage /> },
    { path: "/services", element: <ServicesPage /> },
    { path: "/alerts", element: <AlertsPage /> },
    { path: "/settings", element: <SettingsPage /> },
    { path: "/settings/:section", element: <SettingsPage /> },
    { path: "*", element: nothing },
  ] }],
}])} />, <UpdatingScreen />);
