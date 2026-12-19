"use client";
import Link from "next/link";
import { use } from "react";
import { Tokens, Policies, Integrations, Retention } from "@/components/Settings";

export default function SettingsPage({ params }: { params: Promise<{ project: string }> }) {
  const { project } = use(params);
  return (
    <>
      <h1><Link href={`/projects/${encodeURIComponent(project)}`}>{project}</Link></h1>
      <Tokens project={project} />
      <Policies project={project} />
      <Integrations project={project} />
      <Retention project={project} />
    </>
  );
}
