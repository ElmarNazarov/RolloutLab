"use client";
import Link from "next/link";
import { use } from "react";
import { AuditLog } from "@/components/AuditLog";

export default function AuditPage({ params }: { params: Promise<{ project: string }> }) {
  const { project } = use(params);
  return (
    <>
      <h1><Link href={`/projects/${encodeURIComponent(project)}`}>{project}</Link></h1>
      <AuditLog project={project} />
    </>
  );
}
