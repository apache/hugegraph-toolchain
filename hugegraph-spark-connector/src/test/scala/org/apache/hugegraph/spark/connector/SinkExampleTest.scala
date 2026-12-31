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

package org.apache.hugegraph.spark.connector

import org.apache.hugegraph.driver.HugeClient
import org.apache.hugegraph.spark.connector.utils.HGEnvUtils
import org.apache.hugegraph.structure.graph.Vertex
import org.apache.spark.sql.{SaveMode, SparkSession}
import org.junit.Assert.{assertEquals, assertTrue}
import org.junit.runners.MethodSorters
import org.junit.{AfterClass, BeforeClass, FixMethodOrder, Test}

import java.util
import scala.collection.JavaConverters.iterableAsScalaIterableConverter

object SinkExampleTest {

  var client: HugeClient = _

  val sparkSession: SparkSession = SparkSession.builder()
    .master(HGEnvUtils.sparkTestMaster())
    .config("spark.ui.enabled", "false")
    .config("spark.sql.shuffle.partitions", "2")
    .appName(this.getClass.getSimpleName)
    .getOrCreate()

  @BeforeClass
  def beforeClass(): Unit = {
    HGEnvUtils.createEnv()
    client = HGEnvUtils.getHugeClient
  }

  @AfterClass
  def afterClass(): Unit = {
    HGEnvUtils.destroyEnv()
    sparkSession.stop()
  }
}

@FixMethodOrder(MethodSorters.NAME_ASCENDING)
class SinkExampleTest {

  val client: HugeClient = SinkExampleTest.client
  val sparkSession: SparkSession = SinkExampleTest.sparkSession

  val DEFAULT_ENTRANCE: String = "org.apache.hugegraph.spark.connector.DataSource"
  val DEFAULT_HOST: String = HGEnvUtils.HOST
  val DEFAULT_PORT: String = HGEnvUtils.PORT
  val DEFAULT_GRAPH: String = HGEnvUtils.GRAPH

  @Test
  def testFirstInsertVertexPerson(): Unit = {
    val df = sparkSession.createDataFrame(Seq(
      Tuple3("marko", 29, "Beijing"),
      Tuple3("vadas", 27, "HongKong"),
      Tuple3("Josh", 32, "Beijing"),
      Tuple3("peter", 35, "ShangHai"),
      Tuple3("li,nary", 26, "Wu,han"),
      Tuple3("张三🙂", 18, "杭州"),
    )).toDF("name", "age", "city")

    df.show()

    df.write
      .format(DEFAULT_ENTRANCE)
      .option("host", DEFAULT_HOST)
      .option("port", DEFAULT_PORT)
      .option("graph", DEFAULT_GRAPH)
      .option("protocol", HGEnvUtils.PROTOCOL)
      .options(HGEnvUtils.tlsOptions())
      .option("username", "admin")
      .option("token", "pa")
      .option("data-type", "vertex")
      .option("label", "person")
      .option("id", "name")
      .option("batch-size", 2)
      .mode(SaveMode.Overwrite)
      .save()

    val vertices: util.List[Vertex] = client.graph().listVertices("person")
    assertEquals(6, vertices.size())
    val unicodeVertex = client.graph().getVertex("张三🙂")
    assertEquals("张三🙂", unicodeVertex.properties().get("name"))
    assertEquals("杭州", unicodeVertex.properties().get("city"))
  }

  @Test
  def testFirstInsertVertexSoftware(): Unit = {
    val df = sparkSession.createDataFrame(Seq(
      Tuple4("lop", "java", 328L, "ISBN978-7-107-18618-5"),
      Tuple4("ripple", "python", 199L, "ISBN978-7-100-13678-5"),
    )).toDF("name", "lang", "price", "ISBN")

    df.show()

    df.write
      .format(DEFAULT_ENTRANCE)
      .option("host", DEFAULT_HOST)
      .option("port", DEFAULT_PORT)
      .option("graph", DEFAULT_GRAPH)
      .option("protocol", HGEnvUtils.PROTOCOL)
      .options(HGEnvUtils.tlsOptions())
      .option("username", "admin")
      .option("token", "pa")
      .option("data-type", "vertex")
      .option("label", "software")
      .option("ignored-fields", "ISBN")
      .option("batch-size", 2)
      .mode(SaveMode.Overwrite)
      .save()

    val vertices = client.graph().listVertices("software").asScala.toList
    assertEquals(2, vertices.size)

    for (vertex <- vertices) {
      val properties = vertex.properties()
      assertTrue(!properties.containsKey("ISBN"))
    }
  }

  @Test
  def testSecondInsertEdgeKnows(): Unit = {
    val df = sparkSession.createDataFrame(Seq(
      Tuple4("marko", "vadas", "20160110", 0.5),
      Tuple4("peter", "Josh", "20230801", 1.0),
      Tuple4("peter", "li,nary", "20130220", 2.0)
    )).toDF("source", "target", "date", "weight")

    df.show()

    df.write
      .format(DEFAULT_ENTRANCE)
      .option("host", DEFAULT_HOST)
      .option("port", DEFAULT_PORT)
      .option("graph", DEFAULT_GRAPH)
      .option("protocol", HGEnvUtils.PROTOCOL)
      .options(HGEnvUtils.tlsOptions())
      .option("username", "admin")
      .option("token", "pa")
      .option("data-type", "edge")
      .option("label", "knows")
      .option("source-name", "source")
      .option("target-name", "target")
      .option("batch-size", 2)
      .mode(SaveMode.Overwrite)
      .save()

    val edges = client.graph().listEdges("knows")
    assertEquals(3, edges.size())
  }

  @Test
  def testSecondInsertEdgeCreated(): Unit = {
    val df = sparkSession.createDataFrame(Seq(
      Tuple4("marko", "lop", "20171210", 0.5),
      Tuple4("Josh", "lop", "20091111", 0.4),
      Tuple4("peter", "ripple", "20171210", 1.0),
      Tuple4("vadas", "lop", "20171210", 0.2)
    )).toDF("source", "name", "date", "weight")

    df.show()

    df.write
      .format(DEFAULT_ENTRANCE)
      .option("host", DEFAULT_HOST)
      .option("port", DEFAULT_PORT)
      .option("graph", DEFAULT_GRAPH)
      .option("protocol", HGEnvUtils.PROTOCOL)
      .options(HGEnvUtils.tlsOptions())
      .option("username", "admin")
      .option("token", "pa")
      .option("data-type", "edge")
      .option("label", "created")
      .option("source-name", "source") // customize
      .option("target-name", "name") // pk
      .option("batch-size", 2)
      .mode(SaveMode.Overwrite)
      .save()

    val edges = client.graph().listEdges("created")
    assertEquals(4, edges.size())
  }

  @Test
  def testThirdNullableProperties(): Unit = {
    val options = Map(
      "host" -> DEFAULT_HOST, "port" -> DEFAULT_PORT, "graph" -> DEFAULT_GRAPH,
      "protocol" -> HGEnvUtils.PROTOCOL, "username" -> "admin", "token" -> "pa"
    )
    val existing = new Vertex("person")
    existing.id("alice")
    existing.property("name", "alice")
    existing.property("age", 42)
    client.graph().addVertices(util.Collections.singletonList(existing))
    val people = sparkSession.sql(
      "SELECT 'alice' name, CAST(NULL AS INT) age, '杭州' city " +
      "UNION ALL SELECT 'bob', 0, CAST(NULL AS STRING) " +
      "UNION ALL SELECT 'chris', 5, CAST(NULL AS STRING) " +
      "UNION ALL SELECT 'dana', 21, 'Paris' " +
      "UNION ALL SELECT 'dana', CAST(NULL AS INT), 'London'").coalesce(1)
    people.write.format(DEFAULT_ENTRANCE).options(HGEnvUtils.tlsOptions()).options(options)
      .option("data-type", "vertex").option("label", "person").option("id", "name")
      .mode(SaveMode.Overwrite).save()

    val alice = client.graph().getVertex("alice").properties()
    val bob = client.graph().getVertex("bob").properties()
    assertEquals(42, alice.get("age"))
    assertEquals("杭州", alice.get("city"))
    assertEquals(0, bob.get("age"))
    assertTrue(!bob.containsKey("city"))
    assertEquals(5, client.graph().getVertex("chris").properties().get("age"))

    val dana = client.graph().getVertex("dana").properties()
    assertEquals(21, dana.get("age"))
    assertEquals("London", dana.get("city"))

    client.schema().edgeLabel("visits").sourceLabel("person").targetLabel("person")
      .properties("date", "weight").nullableKeys("weight").ifNotExist().create()
    def writeEdges(rows: String, label: String = "visits"): Unit = {
      sparkSession.sql(rows).coalesce(1).write.format(DEFAULT_ENTRANCE)
        .options(HGEnvUtils.tlsOptions()).options(options)
        .option("data-type", "edge").option("label", label)
        .option("source-name", "src").option("target-name", "dst")
        .mode(SaveMode.Overwrite).save()
    }
    for (endpoint <- Seq("src", "dst")) {
      val other = if (endpoint == "src") "dst" else "src"
      val missing = scala.util.Try(writeEdges(
        s"SELECT 'alice' $other, CAST(NULL AS DOUBLE) weight, '2026' date"))
      assertTrue(missing.failed.get.getMessage.contains(s"Missing edge endpoint field '$endpoint'"))
    }
    assertTrue(client.graph().listEdges("visits").isEmpty)
    writeEdges("SELECT 'alice' src, CAST(2 AS DOUBLE) weight, 'bob' dst, '2026' date")
    writeEdges("SELECT 'alice' src, CAST(NULL AS DOUBLE) weight, 'bob' dst, '2027' date " +
               "UNION ALL SELECT 'chris', CAST(NULL AS DOUBLE), 'alice', '2027' " +
               "UNION ALL SELECT 'bob', 0D, 'alice', '2028'")
    val visits = client.graph().listEdges("visits").asScala.map(e => e.sourceId() -> e).toMap
    assertEquals(3, visits.size)
    assertTrue(!visits("chris").properties().containsKey("weight"))
    assertEquals("alice", visits("chris").targetId())
    assertEquals("2027", visits("alice").properties().get("date"))
    assertEquals(2.0, visits("alice").properties().get("weight"))
    assertEquals(0.0, visits("bob").properties().get("weight"))

    client.schema().edgeLabel("sorted").sourceLabel("person").targetLabel("person")
      .multiTimes().properties("date", "weight", "city").sortKeys("date")
      .nullableKeys("weight", "city").create()
    writeEdges("SELECT 'alice' src, 'bob' dst, '   ' date, 2D weight, 'Paris' city", "sorted")
    val error = scala.util.Try(writeEdges(
      "SELECT 'alice' src, 'bob' dst, '   ' date, CAST(NULL AS DOUBLE) weight", "sorted"))
    assertTrue(error.failed.get.getMessage.contains("empty sort key"))
    assertEquals(2.0, client.graph().listEdges("sorted").get(0).property("weight"))
  }

  @Test
  def testSparsePrimaryKeys(): Unit = {
    val schema = client.schema()
    schema.propertyKey("score").asFloat().create()
    schema.propertyKey("instant").asDate().create()

    def write(label: String, fields: String, filters: Map[String, String] = Map.empty): Unit = {
      sparkSession.sql(s"SELECT $fields").write.format(DEFAULT_ENTRANCE)
        .option("host", DEFAULT_HOST).option("port", DEFAULT_PORT).option("graph", DEFAULT_GRAPH)
        .option("protocol", HGEnvUtils.PROTOCOL).options(HGEnvUtils.tlsOptions())
        .option("username", "admin").option("token", "pa")
        .option("data-type", "vertex").option("label", label).options(filters)
        .mode(SaveMode.Overwrite).save()
    }

    for ((key, expression) <- Seq("score" -> "CAST(1.25 AS FLOAT)",
                                   "instant" -> "1700000000000L", "name" -> "'   '")) {
      val label = "by_" + key
      schema.vertexLabel(label).properties(key, "age", "city").primaryKeys("age", key)
        .nullableKeys("city").create()
      write(label, s"12 age, $expression $key, 'Paris' city")
      val error = scala.util.Try(write(label, s"12 age, $expression $key, CAST(NULL AS STRING) city"))
      assertTrue(error.failed.get.getMessage.contains("Unsupported sparse primary key"))
      assertEquals("Paris", client.graph().listVertices(label).get(0).property("city"))
    }

    schema.vertexLabel("by_language").properties("lang", "age", "city", "price")
      .primaryKeys("lang").nullableKeys("age", "city").create()
    for (filters <- Seq(Map("ignored-fields" -> "price"), Map("selected-fields" -> "lang"))) {
      val error = scala.util.Try(write("by_language", "'bad' lang, CAST(NULL AS DOUBLE) price", filters))
      assertTrue(error.failed.get.getMessage.contains("Writes with nulls require property 'price'"))
    }
    assertTrue(client.graph().listVertices("by_language").isEmpty)
    write("by_language", "'scala' lang, 42 age, 'Paris' city, 5D price, CAST(NULL AS INT) extra",
      Map("ignored-fields" -> "extra"))
    for (language <- Seq("scala", "new")) {
      val error = scala.util.Try(write("by_language", s"'$language' lang, CAST(NULL AS INT) age"))
      assertTrue(error.failed.get.getMessage.contains("Writes with nulls require property 'price'"))
    }
    assertEquals(1, client.graph().listVertices("by_language").size())
    write("by_language", "'scala' lang, CAST(NULL AS INT) age, 6D price")
    val kept = client.graph().listVertices("by_language").get(0)
    assertEquals(42, kept.property("age"))
    assertEquals("Paris", kept.property("city"))
    assertEquals(6.0, kept.property("price"))

    schema.vertexLabel("by_price").properties("price", "age", "city")
      .primaryKeys("price").nullableKeys("city").create()
    for (number <- Seq("NaN", "Infinity", "-Infinity")) {
      val key = s"CAST('$number' AS DOUBLE) price"
      write("by_price", s"$key, 42 age, 'Paris' city")
      val error = scala.util.Try(write("by_price", s"$key, 43 age, CAST(NULL AS STRING) city"))
      assertTrue(error.failed.get.getMessage.contains("Unsupported sparse primary key"))
    }
    write("by_price", "1.25D price, 42 age, 'Paris' city")
    write("by_price", "1.25D price, 43 age, CAST(NULL AS STRING) city")
    val prices = client.graph().listVertices("by_price")
    assertEquals(4, prices.size())
    prices.asScala.foreach { vertex =>
      assertEquals("Paris", vertex.property("city"))
      assertEquals(if (vertex.property("price") == 1.25) 43 else 42, vertex.property("age"))
    }
  }
}
