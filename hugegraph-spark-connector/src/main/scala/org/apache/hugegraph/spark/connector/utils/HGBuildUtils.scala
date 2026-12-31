/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership. The ASF
 * licenses this file to You under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
 * WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
 * License for the specific language governing permissions and limitations
 * under the License.
 */

package org.apache.hugegraph.spark.connector.utils

import org.apache.hugegraph.spark.connector.builder.{EdgeBuilder, ElementBuilder, VertexBuilder}
import org.apache.hugegraph.spark.connector.client.HGLoadContext
import org.apache.hugegraph.structure.graph.{BatchEdgeRequest, BatchVertexRequest, Edge, UpdateStrategy, Vertex}
import org.apache.spark.sql.catalyst.InternalRow
import org.apache.spark.sql.types.StructType
import org.apache.spark.unsafe.types.UTF8String

import scala.collection.JavaConverters.{collectionAsScalaIterableConverter, seqAsJavaListConverter}

object HGBuildUtils {

  private def rowValues(row: InternalRow, schema: StructType): Array[AnyRef] = {
    // Preserve column positions because the edge builder caches endpoint indices.
    Array.tabulate[AnyRef](schema.length) { idx =>
      if (row.isNullAt(idx)) {
        null
      } else {
        row.get(idx, schema(idx).dataType) match {
          case text: UTF8String => text.toString
          case value => value.asInstanceOf[AnyRef]
        }
      }
    }
  }

  def buildVertices(row: InternalRow, schema: StructType, builder: VertexBuilder): List[Vertex] = {
    builder.build(schema.names, rowValues(row, schema)).asScala.toList
  }

  def buildEdges(row: InternalRow, schema: StructType, builder: EdgeBuilder): List[Edge] = {
    builder.build(schema.names, rowValues(row, schema)).asScala.toList
  }

  // Group only consecutive rows with the same omitted keys. An insert replaces the
  // element, while a batch update retains the stored value of a missing update key.
  private[connector] def omittedKeys(row: InternalRow, schema: StructType,
                                     builder: ElementBuilder[_]): Set[String] = {
    if (!row.anyNull) return Set.empty
    schema.indices.iterator.filter(row.isNullAt).map(schema(_).name)
      .filter(builder.includesField).map(builder.mapping().mappingField).toSet
  }

  def saveVertices(context: HGLoadContext, vertices: List[Vertex]): List[Vertex] = {
    context.client().graph().addVertices(vertices.asJava).asScala.toList
  }

  private[connector] def saveVertices(context: HGLoadContext, vertices: List[Vertex],
                                      omitted: Set[String]): List[Vertex] = {
    if (omitted.isEmpty) return saveVertices(context, vertices)
    val request = BatchVertexRequest.createBuilder().vertices(vertices.asJava)
    omitted.foreach(key => request.updatingStrategy(key, UpdateStrategy.OVERRIDE))
    context.client().graph().updateVertices(request.build()).asScala.toList
  }

  def saveEdges(context: HGLoadContext, edges: List[Edge]): List[Edge] = {
    context.client().graph().addEdges(edges.asJava).asScala.toList
  }

  private[connector] def saveEdges(context: HGLoadContext, edges: List[Edge],
                                   omitted: Set[String]): List[Edge] = {
    if (omitted.isEmpty) return saveEdges(context, edges)
    // Keep the same endpoint checks as GraphManager.addEdges(edges).
    val request = BatchEdgeRequest.createBuilder().edges(edges.asJava).checkVertex(true)
    omitted.foreach(key => request.updatingStrategy(key, UpdateStrategy.OVERRIDE))
    context.client().graph().updateEdges(request.build()).asScala.toList
  }
}
