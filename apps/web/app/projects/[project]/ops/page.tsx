"use client";
import Link from "next/link";
import { use } from "react";
import { Ops } from "@/components/Ops";

export default function OpsPage({ params }: { params: Promise<{ project: string }> }) {
  const { project } = use(params);
  return (
    <>
      <h1><Link href={`/projects/${encodeURIComponent(project)}`}>{project}</Link></h1>
      <Ops project={project} />
    </>
  );
}
