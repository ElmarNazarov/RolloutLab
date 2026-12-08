"use client";
import Link from "next/link";
import { use } from "react";
import { Members } from "@/components/Members";

export default function MembersPage({ params }: { params: Promise<{ project: string }> }) {
  const { project } = use(params);
  return (
    <>
      <h1><Link href={`/projects/${encodeURIComponent(project)}`}>{project}</Link></h1>
      <Members project={project} />
    </>
  );
}
