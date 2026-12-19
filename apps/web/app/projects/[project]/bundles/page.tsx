"use client";
import Link from "next/link";
import { use } from "react";
import { Bundles } from "@/components/Bundles";

export default function BundlesPage({ params }: { params: Promise<{ project: string }> }) {
  const { project } = use(params);
  return (
    <>
      <h1><Link href={`/projects/${encodeURIComponent(project)}`}>{project}</Link></h1>
      <Bundles project={project} />
    </>
  );
}
